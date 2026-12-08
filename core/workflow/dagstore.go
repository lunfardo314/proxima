package workflow

import (
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/peering"
	"github.com/lunfardo314/proxima/txstore"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/spf13/viper"
)

const (
	// branchListMaxSlots bounds the slot range of one PullBranchList request, so one request costs
	// a node at most this many slot scans of its txstore.
	branchListMaxSlots = 150

	// The txstore keeps at least this much history behind the dagstores' sealed branch: the reach
	// of forward sync, which other nodes serve from their txstore.
	defaultTxStoreKeepSlots = 17480 // about two days
	minTxStoreKeepSlots     = 8740  // about one day

	// The purger drops the slots below the floor once a period's worth of them has gathered, not
	// slot by slot: each drop blocks the txstore's writes for a few seconds whatever its size.
	defaultReclaimPeriodSlots = 2160 // about six hours
	minReclaimPeriodSlots     = 360  // about one hour
	// A node catching up drops at most this many slots at once, a few minutes apart.
	maxDropSlots     = 20000
	minDropInterval  = 5 * time.Minute
	purgeRoundPeriod = time.Minute
)

// txStorePurger deletes the node's txstore from the oldest slot up to the floor: the newest sealed
// branch a trusted dagstore announced, on this node's own lineage, minus keepSlots. The floor only
// rises; without a heartbeat nothing is deleted.
type txStorePurger struct {
	keepSlots    uint32
	reclaimSlots uint32
	floor        atomic.Uint32
	// next is the first slot not yet dropped, found once from the store; a transaction stored
	// below it later, which only an old pull does, stays until the next restart finds it
	next        atomic.Uint32
	started     bool
	lastDrop    time.Time
	floorGauge  prometheus.Gauge
	slotsPurged prometheus.Counter
}

// serveDAGStores answers the lineage requests of the node's trusted dagstores, from the txstore
// alone: the lineage a dagstore needs reaches back as far as the txstore does, the ledger state
// does not. It also starts the purger, which needs its own opt-in: declaring a dagstore never
// deletes anything by itself.
func (w *Workflow) serveDAGStores() {
	if !w.peers.HasTrustedDAGStores() {
		return
	}
	w.peers.OnPullLRB(w.answerPullLRB)
	w.peers.OnPullBranchList(w.answerPullBranchList)
	if viper.GetBool("txstore.purge") {
		w.startTxStorePurger()
	}
}

func (w *Workflow) answerPullLRB(from peer.ID) {
	lrb := w.GetLatestReliableBranch()
	if lrb == nil {
		return
	}
	r := peering.LRBReply{LRB: lrb.Stem.ID.TransactionID()}
	// a purging node knows its oldest slot; searching for it would walk the purged range
	if w.purger != nil {
		r.OldestSlot, r.PurgeFloor = w.purger.next.Load(), w.purger.floor.Load()
	} else if src, ok := w.TxBytesStore().(txstore.Iterable); ok {
		r.OldestSlot, _ = txstore.OldestSlot(src)
	}
	w.peers.SendLRBReply(from, r)
}

func (w *Workflow) answerPullBranchList(from peer.ID, fromSlot, toSlot uint32) {
	src, ok := w.TxBytesStore().(txstore.Iterable)
	if !ok || toSlot < fromSlot || toSlot-fromSlot >= branchListMaxSlots {
		return
	}
	entries := make([]peering.BranchListEntry, 0)
	for slot := fromSlot; ; slot++ {
		for _, branchID := range txstore.BranchesInSlot(src, slot) {
			tx, err := transaction.Parse(w.TxBytesStore().GetTxBytes(&branchID))
			if err != nil {
				continue
			}
			if pred, ok := tx.StemPredecessor(); ok {
				entries = append(entries, peering.BranchListEntry{Branch: branchID, Predecessor: pred})
			}
		}
		if slot == toSlot {
			break
		}
	}
	w.peers.SendBranchListReply(from, fromSlot, toSlot, entries)
}

func (w *Workflow) startTxStorePurger() {
	store, ok := w.TxBytesStore().(*txstore.SimpleTxBytesStore)
	if !ok {
		w.Log().Warnf("[txstore purger] the txstore cannot delete; purging is off")
		return
	}
	keep := viper.GetInt("txstore.keep_slots")
	if keep == 0 {
		keep = defaultTxStoreKeepSlots
	}
	if keep < minTxStoreKeepSlots {
		w.Log().Warnf("[txstore purger] txstore.keep_slots %d is below the minimum, %d is used", keep, minTxStoreKeepSlots)
		keep = minTxStoreKeepSlots
	}
	reclaim := viper.GetInt("txstore.reclaim_period_slots")
	if reclaim == 0 {
		reclaim = defaultReclaimPeriodSlots
	}
	if reclaim < minReclaimPeriodSlots {
		w.Log().Warnf("[txstore purger] txstore.reclaim_period_slots %d is below the minimum, %d is used", reclaim, minReclaimPeriodSlots)
		reclaim = minReclaimPeriodSlots
	}
	p := &txStorePurger{
		keepSlots:    uint32(keep),
		reclaimSlots: uint32(reclaim),
		floorGauge: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "proxima_txstore_purge_floor",
			Help: "slot below which the txstore is deleted: the trusted dagstores' sealed branch minus txstore.keep_slots",
		}),
		slotsPurged: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "proxima_txstore_slots_purged",
			Help: "slots deleted from the txstore by the purger",
		}),
	}
	w.MetricsRegistry().MustRegister(p.floorGauge, p.slotsPurged)
	w.purger = p

	w.peers.OnDAGStoreHeartbeat(func(from peer.ID, trusted bool, hb peering.DAGStoreHeartbeat) {
		if trusted {
			w.raisePurgeFloor(hb.SealedBranch)
		}
	})
	w.RepeatInBackground("txstore_purger", purgeRoundPeriod, func() bool {
		w.purgeRound(store)
		return true
	})
	w.Log().Infof("[txstore purger] on: keeping %d slots behind the trusted dagstores' sealed branch, dropping every %d slots", p.keepSlots, p.reclaimSlots)
}

// raisePurgeFloor takes a sealed branch announced by a trusted dagstore. It counts only if this
// node has committed it, i.e. it is on the node's own lineage: a node on another fork deletes
// nothing until a branch of its own lineage is sealed.
func (w *Workflow) raisePurgeFloor(sealed base.TransactionID) {
	if !sealed.IsBranchTransaction() || sealed.Slot() <= w.purger.keepSlots {
		return
	}
	if _, found := multistate.FetchRootRecord(w.StateStore(), sealed); !found {
		return
	}
	floor := sealed.Slot() - w.purger.keepSlots
	for {
		cur := w.purger.floor.Load()
		if floor <= cur {
			return
		}
		if w.purger.floor.CompareAndSwap(cur, floor) {
			w.purger.floorGauge.Set(float64(floor))
			return
		}
	}
}

// purgeRound drops the slots below the floor once at least a period's worth has gathered, at most
// maxDropSlots at a time and not twice within minDropInterval.
func (w *Workflow) purgeRound(store *txstore.SimpleTxBytesStore) {
	p := w.purger
	floor := p.floor.Load()
	if !p.started {
		oldest, found := txstore.OldestSlot(store)
		if !found {
			if floor == 0 {
				return // empty store and no floor yet: nothing to start from
			}
			oldest = floor
		}
		p.next.Store(oldest)
		p.started = true
	}
	next := p.next.Load()
	if floor < next+p.reclaimSlots || time.Since(p.lastDrop) < minDropInterval {
		return
	}
	to := min(floor, next+maxDropSlots)
	start := time.Now()
	if err := store.DropSlots(next, to); err != nil {
		w.Log().Errorf("[txstore purger] slots %d-%d: %v", next, to-1, err)
		return
	}
	p.next.Store(to)
	p.lastDrop = time.Now()
	p.slotsPurged.Add(float64(to - next))
	w.Log().Infof("[txstore purger] dropped slots %d-%d in %v, writes waited meanwhile", next, to-1, time.Since(start).Round(time.Millisecond))
}

// TxStoreKeepSlots is how many slots of history the txstore keeps while the purger runs, 0 when
// it does not: older transactions are then only at the trusted dagstores.
func (w *Workflow) TxStoreKeepSlots() uint32 {
	if w.purger == nil {
		return 0
	}
	return w.purger.keepSlots
}

// IsPurgedTxID tells whether the txid is older than what this node's txstore keeps.
func (w *Workflow) IsPurgedTxID(txid base.TransactionID) bool {
	keep := w.TxStoreKeepSlots()
	return keep > 0 && txid.Slot()+keep < ledger.SlotNow()
}

package backlog

import (
	"bytes"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/set"
	"golang.org/x/exp/maps"
)

type (
	Environment interface {
		global.NodeGlobal
		attacher.Environment
		ListenToControllerAccount(account ledger.Controller, fun func(wOut vertex.WrappedOutput))
		SequencerID() base.ChainID
		SequencerName() string
		GetLatestMilestone(seqID base.ChainID) *vertex.WrappedTx
		LatestMilestonesDescending(filter ...func(seqID base.ChainID, vid *vertex.WrappedTx) bool) []*vertex.WrappedTx
		LatestMilestonesShuffled(filter ...func(seqID base.ChainID, vid *vertex.WrappedTx) bool) []*vertex.WrappedTx
		NumSequencerTips() int
		BacklogTTLSlots() (int, int)
		MustEnsureBranch(txid base.TransactionID) *vertex.WrappedTx
		Vertices() []*vertex.WrappedTx
		EvidenceBacklogSize(size int)
		// MineRuleFilter returns, for a target slot, whether a milestone may be endorsed
		// under the canonical winner rule of mine transits (kb/mine_settlement_upgrade.md)
		MineRuleFilter(targetSlot uint32) func(vid *vertex.WrappedTx) bool
	}

	TagAlongBacklog struct {
		Environment
		startTipsBranchID        base.TransactionID // the branch the start tips were last loaded from
		mutex                    sync.RWMutex
		outputs                  map[vertex.WrappedOutput]time.Time
		outputCount              int
		removedOutputsSinceReset int
		lastOutputArrived        time.Time
		blacklist                map[base.OutputID]time.Time
		// permanent rejections by reason, for logging (rejections.go)
		rejections map[string]*rejectionRecord
	}

	Stats struct {
		NumOtherSequencers       int
		NumOutputs               int
		OutputCount              int
		RemovedOutputsSinceReset int
	}
)

const blacklistTTL = 5 * time.Minute

const TraceTag = "backlog"

func New(env Environment) (*TagAlongBacklog, error) {
	seqID := env.SequencerID()
	ret := &TagAlongBacklog{
		Environment: env,
		outputs:     make(map[vertex.WrappedOutput]time.Time),
		blacklist:   make(map[base.OutputID]time.Time),
		rejections:  make(map[string]*rejectionRecord),
	}
	env.Tracef(TraceTag, "starting input backlog for the sequencer %s..", env.SequencerName)

	// start listening to chain-locked account. Tag-along outputs
	env.ListenToControllerAccount(ledger.ChainLockFromChainID(seqID), func(wOut vertex.WrappedOutput) {
		env.Tracef(TraceTag, "[%s] output IN: %s", ret.SequencerName, wOut.IDStringShort)

		// read before taking the backlog lock: it unwraps the own-milestone
		// vertex, and holding both locks at once is the lock-ordering cycle
		// with proposers that this package avoids everywhere else
		minFee := ret.minimumFee()

		ret.mutex.Lock()
		defer ret.mutex.Unlock()

		txid := wOut.VID.ID()
		if _, already := ret.outputs[wOut]; already {
			env.Tracef(TraceTag, "repeating output %s", wOut.IDStringShort)
			return
		}
		oidShort := wOut.IDStringShort()
		if !ret.checkCandidate(wOut, minFee) {
			env.LogTx(time.Now(), fmt.Sprintf("backlog[%s]: output %s candidate rejected", env.SequencerName(), oidShort), txid)
			return
		}
		// new output -> put it into the map
		nowis := time.Now()
		ret.outputs[wOut] = nowis
		ret.lastOutputArrived = nowis
		ret.outputCount++
		env.Tracef(TraceTag, "output included into input backlog: %s (total: %d)", wOut.IDStringShort, len(ret.outputs))
		env.LogTx(time.Now(), fmt.Sprintf("backlog[%s]: output %s enrolled (total: %d)", env.SequencerName(), oidShort, len(ret.outputs)), txid)
	})

	const (
		backlogCleanupPeriod   = time.Second
		recreateMapPeriod      = time.Minute
		blacklistCleanupPeriod = 30 * time.Second
	)
	// start periodic cleanup in background
	env.RepeatInBackground(env.SequencerName()+"_backlogCleanup", backlogCleanupPeriod, func() bool {
		if n, remain := ret.purgeBacklog(); n > 0 {
			ret.LogTopicf("tag_along", 1, "deleted %d outputs from the backlog, remain %d", n, remain)
		}
		return true
	})
	// start periodic reallocation of the map
	env.RepeatInBackground(env.SequencerName()+"_backlogRecreateMap", recreateMapPeriod, func() bool {
		ret.recreateMap()
		return true
	})
	// start periodic blacklist cleanup
	env.RepeatInBackground(env.SequencerName()+"_backlogBlacklistCleanup", blacklistCleanupPeriod, func() bool {
		ret.cleanBlacklist()
		ret.flushRejections()
		return true
	})
	return ret, nil
}

func (b *TagAlongBacklog) ArrivedOutputsSince(t time.Time) bool {
	b.mutex.RLock()
	defer b.mutex.RUnlock()

	return b.lastOutputArrived.After(t)
}

// minimumFee is the minimum tag-along fee this sequencer currently declares,
// read off its own latest milestone so that a change made with set-params takes
// effect without a restart. No milestone yet (startup) means no floor.
func (b *TagAlongBacklog) minimumFee() uint64 {
	vid := b.GetLatestMilestone(b.SequencerID())
	if vid == nil {
		return 0
	}
	sd := b.ParseMilestoneData(vid)
	if sd == nil {
		return 0
	}
	return sd.MinimumFee()
}

// checkCandidate if returns false, it is unreferenced, otherwise referenced.
// minFee is the declared minimum tag-along fee, passed in because reading it
// unwraps a vertex and the caller holds the backlog mutex.
func (b *TagAlongBacklog) checkCandidate(wOut vertex.WrappedOutput, minFee uint64) bool {
	oid := wOut.DecodeID()
	if _, inBlacklist := b.blacklist[oid]; inBlacklist {
		return false
	}
	if wOut.VID.IsBranchTransaction() {
		// outputs of branch transactions are filtered out
		return false
	}
	if wOut.VID.GetTxStatus() == vertex.Bad {
		return false
	}
	o, err := wOut.VID.OutputAt(wOut.Index)
	if err != nil {
		return false
	}
	if o == nil {
		return true
	}
	if o.ChainConstraint() != nil {
		// filter out all chain constrained outputs
		return false
	}
	lockName := wOut.Lock().Name()
	if lockName != ledger.TagAlongLockName && lockName != ledger.ChainLockName {
		// filter out all which cannot be consumed by the sequencer
		return false
	}
	// the declared minimum fee is the price of being sequenced: an output that
	// does not meet it is refused at the door, so underpaying senders cannot
	// occupy the backlog
	if balance := o.TokenBalance(); balance < minFee {
		b.LogTopicf("tag_along", 1, "output %s rejected: fee %s is below the declared minimum %s",
			wOut.IDStringShort, func() string { return util.Th(balance) }, func() string { return util.Th(minFee) })
		return false
	}
	return true
}

// CandidatesToEndorseSorted returns descending (by coverage) list of transactions which can be endorsed from the given timestamp
func (b *TagAlongBacklog) CandidatesToEndorseSorted(targetTs base.LedgerTime) []*vertex.WrappedTx {
	return b.withoutMineRuleDeviations(b.LatestMilestonesDescending(b.endorsableFrom(targetTs)), targetTs.Slot)
}

// CandidatesToEndorseShuffled returns randomly ordered list of transactions which can be endorsed from the given timestamp
func (b *TagAlongBacklog) CandidatesToEndorseShuffled(targetTs base.LedgerTime) []*vertex.WrappedTx {
	return b.withoutMineRuleDeviations(b.LatestMilestonesShuffled(b.endorsableFrom(targetTs)), targetTs.Slot)
}

// withoutMineRuleDeviations drops the milestones that took a mine transit against the
// canonical winner rule, or are built on one within the slot: following such a milestone is
// what lets it decide the slot. The rest keep their order: which lineage to follow is left to
// coverage. Applied outside the tippool lock, which the tippool filter runs under, since the
// check reads the tippool and the tx store.
func (b *TagAlongBacklog) withoutMineRuleDeviations(candidates []*vertex.WrappedTx, targetSlot uint32) []*vertex.WrappedTx {
	if len(candidates) == 0 {
		return candidates
	}
	check := b.MineRuleFilter(targetSlot)
	ret := make([]*vertex.WrappedTx, 0, len(candidates))
	for _, vid := range candidates {
		if check(vid) {
			ret = append(ret, vid)
		}
	}
	return ret
}

// endorsableFrom is the filter on the latest milestones for what a milestone at targetTs may
// endorse: another sequencer's milestone of the same slot, with a baseline, at least one tick
// earlier, as the ledger requires of an endorsement. Requiring more, such as the pace, which the
// ledger applies to consumed outputs only, hides from this sequencer what any other may endorse:
// at the end of a slot, a milestone of its last ticks. A bootstrap transaction is endorsed only while this node sees the network as stuck at
// the target slot, the condition under which it would issue one itself: in a branching network
// a bootstrap transaction comes from a node that is stuck or mis-clocked, re-anchors to a
// committed output that a newer branch may already have spent, and adds nothing but the
// sender's own balance. Endorsing it would keep that sender settled and listed as active.
func (b *TagAlongBacklog) endorsableFrom(targetTs base.LedgerTime) func(seqID base.ChainID, vid *vertex.WrappedTx) bool {
	targetSlot := targetTs.Slot
	ownSeqID := b.SequencerID()
	stuck := true
	if lrb := b.Branches().FindLatestReliableBranch(); lrb != nil {
		stuck = global.NetworkStuckAt(lrb.Stem.ID.Slot(), targetSlot)
	}
	return func(seqID base.ChainID, vid *vertex.WrappedTx) bool {
		if _, ok := vid.BaselineBranch(); !ok {
			return false
		}
		if vid.Slot() != targetSlot || seqID == ownSeqID || !vid.Timestamp().Before(targetTs) {
			return false
		}
		return stuck || !vid.IsBootstrapMode()
	}
}

func (b *TagAlongBacklog) GetOwnLatestMilestoneTx() *vertex.WrappedTx {
	return b.GetLatestMilestone(b.SequencerID())
}

// HoldsMineTransitOfSlot reports whether the backlog holds an output of a mine transit
// of the given slot
func (b *TagAlongBacklog) HoldsMineTransitOfSlot(slot uint32) (ret bool) {
	b.IterateOutputs(func(wOut vertex.WrappedOutput) bool {
		if wOut.VID.Slot() != slot || wOut.VID.IsSequencerTransaction() {
			return true
		}
		if tx := wOut.VID.GetTransaction(); tx != nil && tx.IsMiningTransaction() {
			ret = true
			return false
		}
		return true
	})
	return
}

func (b *TagAlongBacklog) IterateOutputs(fun func(wOut vertex.WrappedOutput) bool) {
	// Collect outputs under the lock, then iterate without holding it.
	// This prevents deadlocks where the callback accesses WrappedTx locks
	// while the backlog RLock blocks writers, creating lock-ordering cycles.
	b.mutex.RLock()
	snapshot := make([]vertex.WrappedOutput, 0, len(b.outputs))
	for wOut := range b.outputs {
		oid := wOut.DecodeID()
		if !b._isInBlacklist(oid) {
			snapshot = append(snapshot, wOut)
		}
	}
	b.mutex.RUnlock()

	for _, wOut := range snapshot {
		if !fun(wOut) {
			return
		}
	}
}

func (b *TagAlongBacklog) AddToBlacklist(wOut vertex.WrappedOutput) {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	oid := wOut.DecodeID()
	if _, already := b.blacklist[oid]; !already {
		b.blacklist[oid] = time.Now().Add(blacklistTTL)
		delete(b.outputs, wOut)
		b.LogTx(time.Now(), fmt.Sprintf("backlog[%s]: output %s blacklisted", b.SequencerName(), wOut.IDStringShort()), wOut.VID.ID())
	}
}

// BlacklistOutputID blacklists an output known only by its ID, such as a consumed output that
// made a built milestone invalid.
func (b *TagAlongBacklog) BlacklistOutputID(oid base.OutputID) {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	if _, already := b.blacklist[oid]; already {
		return
	}
	b.blacklist[oid] = time.Now().Add(blacklistTTL)
	for wOut := range b.outputs {
		if wOut.DecodeID() == oid {
			delete(b.outputs, wOut)
		}
	}
	b.Log().Infof("backlog[%s]: output %s blacklisted: it made a milestone invalid", b.SequencerName(), oid.StringShort())
}

// RemoveOutput removes a specific output from the backlog.
// Used when an output is known to be already consumed in the ledger state.
func (b *TagAlongBacklog) RemoveOutput(wOut vertex.WrappedOutput) {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	if _, exists := b.outputs[wOut]; exists {
		delete(b.outputs, wOut)
		b.removedOutputsSinceReset++
		b.LogTx(time.Now(), fmt.Sprintf("backlog[%s]: output %s removed (already consumed)", b.SequencerName(), wOut.IDStringShort()), wOut.VID.ID())
	}
}

func (b *TagAlongBacklog) _isInBlacklist(oid base.OutputID) bool {
	_, found := b.blacklist[oid]
	return found
}

func (b *TagAlongBacklog) IsInBlacklist(oid base.OutputID) bool {
	b.mutex.RLock()
	defer b.mutex.RUnlock()

	return b._isInBlacklist(oid)
}

func (b *TagAlongBacklog) cleanBlacklist() {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	nowis := time.Now()
	for oid, ttl := range b.blacklist {
		if ttl.Before(nowis) {
			delete(b.blacklist, oid)
		}
	}
}

func (b *TagAlongBacklog) NumOutputsInBuffer() int {
	b.mutex.RLock()
	defer b.mutex.RUnlock()

	return len(b.outputs)
}

// IsVertexReferenced returns true if any output in the backlog references the given vertex.
func (b *TagAlongBacklog) IsVertexReferenced(vid *vertex.WrappedTx) bool {
	b.mutex.RLock()
	defer b.mutex.RUnlock()

	for wOut := range b.outputs {
		if wOut.VID == vid {
			return true
		}
	}
	return false
}

func (b *TagAlongBacklog) getStatsAndReset() (ret Stats) {
	b.mutex.RLock()
	defer b.mutex.RUnlock()

	ret = Stats{
		NumOtherSequencers:       b.NumSequencerTips(),
		NumOutputs:               len(b.outputs),
		OutputCount:              b.outputCount,
		RemovedOutputsSinceReset: b.removedOutputsSinceReset,
	}
	b.removedOutputsSinceReset = 0
	return
}

func (b *TagAlongBacklog) numOutputs() int {
	b.mutex.RLock()
	defer b.mutex.RUnlock()

	return len(b.outputs)
}

func (b *TagAlongBacklog) purgeBacklog() (int, int) {
	ttlTagAlongSlots, ttlDelegationSlots := b.BacklogTTLSlots()
	_ = ttlDelegationSlots
	horizonTagAlong := time.Now().Add(-time.Duration(ttlTagAlongSlots) * ledger.L(0).SlotDuration())

	// snapshot outputs under the lock, then check LockName() without holding it.
	// LockName() calls vid.RUnwrap which takes vid.mutex.RLock — holding backlog.mutex
	// at the same time creates a lock-ordering cycle with proposers that hold vid.mutex
	// and need backlog.mutex.
	b.mutex.RLock()
	type candidate struct {
		wOut      vertex.WrappedOutput
		whenAdded time.Time
	}
	snapshot := make([]candidate, 0, len(b.outputs))
	for wOut, whenAdded := range b.outputs {
		snapshot = append(snapshot, candidate{wOut, whenAdded})
	}
	b.mutex.RUnlock()

	// check LockName, TTL and the declared minimum fee outside the lock.
	// Re-checking the fee here, and not only at the door, is what makes a
	// raised minimum apply to outputs already enrolled under the old one.
	minFee := b.minimumFee()
	var toDelete []vertex.WrappedOutput
	for _, c := range snapshot {
		n := c.wOut.LockName()
		if n != ledger.TagAlongLockName && n != ledger.ChainLockName {
			b.Log().Fatalf("unexpected type of the lock in backlog: '%s'", n)
		}
		if c.whenAdded.Before(horizonTagAlong) {
			toDelete = append(toDelete, c.wOut)
			continue
		}
		if o, err := c.wOut.VID.OutputAt(c.wOut.Index); err == nil && o != nil && o.TokenBalance() < minFee {
			toDelete = append(toDelete, c.wOut)
		}
	}

	// depth-based cleanup: remove outputs consumed in the LRB state. Only
	// outputs old enough are checked (slot + backlogPurgeDepth <= lrb slot),
	// and only an output whose transaction the state knows counts as consumed:
	// one that is merely absent was never included, which happens to a
	// request that arrives while the sequencers stall and the reliable branch
	// then jumps several slots at once. Such an output stays until its TTL.
	const backlogPurgeDepth uint32 = 2
	lrb := b.Branches().FindLatestReliableBranch()
	if lrb != nil {
		lrbSlot := lrb.Stem.ID.Slot()
		rdr := multistate.MustNewSugaredReadableState(b.StateStore(), lrb.Root, 0)
		for _, c := range snapshot {
			if c.wOut.Slot()+backlogPurgeDepth > lrbSlot {
				continue
			}
			if rdr.OutputIsConsumed(c.wOut.DecodeID()) {
				toDelete = append(toDelete, c.wOut)
			}
		}
	}

	// delete under write lock
	b.mutex.Lock()
	for _, wOut := range toDelete {
		delete(b.outputs, wOut)
	}
	remaining := len(b.outputs)
	b.mutex.Unlock()

	for _, wOut := range toDelete {
		b.LogTx(time.Now(), fmt.Sprintf("backlog[%s]: output %s purged (TTL/consumed)", b.SequencerName(), wOut.IDStringShort()), wOut.VID.ID())
	}

	b.EvidenceBacklogSize(remaining)
	return len(toDelete), remaining
}

// producesOutputFor tells whether a transaction produces an output the controller can unlock, by the
// rule of the controller account listener.
func producesOutputFor(vid *vertex.WrappedTx, cid []byte) (ret bool) {
	tx := vid.GetTransaction()
	if tx == nil {
		return false
	}
	tx.ForEachProducedOutput(func(_ byte, o *ledger.Output, _ base.OutputID) bool {
		for _, v := range o.IndexValues() {
			if bytes.Equal(v, cid) {
				ret = true
				return false
			}
		}
		return true
	})
	return
}

func (b *TagAlongBacklog) recreateMap() {
	b.mutex.Lock()
	defer b.mutex.Unlock()

	b.outputs = maps.Clone(b.outputs)
}

// LoadSequencerStartTips loads tip transactions relevant to the sequencer startup from persistent state to the memDAG
// StartTipsBranchID is the branch the start tips were last loaded from.
func (b *TagAlongBacklog) StartTipsBranchID() base.TransactionID {
	return b.startTipsBranchID
}

func (b *TagAlongBacklog) LoadSequencerStartTips(seqID base.ChainID) error {
	branchData := b.Branches().FindLatestReliableBranch()
	if branchData == nil {
		return fmt.Errorf("LoadSequencerStartTips: can't find latest reliable branch (LRB) with fraction %s",
			global.FractionHealthyBranchAt(ledger.TimeNow().Slot).String())
	}
	loadedTxs := set.New[*vertex.WrappedTx]()
	nowSlot := ledger.TimeNow().Slot
	brid := branchData.TxID()
	b.startTipsBranchID = brid
	b.Log().Infof("loading sequencer tips for %s from branch %s, %d slots back from (current slot is %d)",
		seqID.StringShort(), brid.StringShort(), nowSlot-brid.Slot(), nowSlot)

	rdr := multistate.MustNewSugaredReadableState(b.StateStore(), branchData.Root, 0)
	vidBranch := b.MustEnsureBranch(branchData.Stem.ID.TransactionID())
	loadedTxs.Insert(vidBranch)

	// load sequencer output for the chain
	chainOut, err := rdr.GetChainOutputWithID(seqID)
	if err != nil {
		return fmt.Errorf("LoadSequencerStartTips: can't load chain output for %s: %w", seqID.StringShort(), err)
	}
	wOut := attacher.AttachOutputWithID(*chainOut, b, attacher.WithInvokedBy("LoadSequencerStartTips"))
	loadedTxs.Insert(wOut.VID)

	b.Log().Infof("loaded sequencer start output from branch %s\n%s",
		vidBranch.IDShortString(), chainOut.LinesSource("         ").String())

	// Load pending tag-along outputs from the slots in which one can still be taken: the target unlocks a
	// tag-along only within TagAlongSlots of it, and the backlog keeps an output no longer than its TTL.
	// Reading only those slots of the index keeps the load independent of the chain's history, and an
	// output is loaded only if its lock names the chain: anyone can name it in an output's index values.
	cid := ledger.ChainLockFromChainID(seqID).ControllerID()
	ttlTagAlongSlots, _ := b.BacklogTTLSlots()
	window := max(ledger.L(nowSlot).TagAlongSlots, uint32(ttlTagAlongSlots))
	fromSlot := uint32(0)
	if nowSlot > window {
		fromSlot = nowSlot - window
	}
	var pending []ledger.OutputWithID
	for slot := fromSlot; slot <= brid.Slot(); slot++ {
		err = rdr.IterateUTXOsForControllerInSlot(cid, slot, func(oid base.OutputID, odata []byte) bool {
			o, err := ledger.OutputFromBytes(odata)
			util.AssertNoError(err)
			if slices.ContainsFunc(o.Lock().IndexValues(), func(v []byte) bool { return bytes.Equal(v, cid) }) {
				pending = append(pending, ledger.OutputWithID{ID: oid, Output: o})
			}
			return true
		})
		util.AssertNoError(err)
	}
	for _, o := range pending {
		wOut = attacher.AttachOutputWithID(o, b, attacher.WithInvokedBy("LoadSequencerStartTips"))
		b.Log().Infof("loaded tag-along input for sequencer %s: %s from branch %s", seqID.StringShort(), o.ID.StringShort(), vidBranch.IDShortString())
		loadedTxs.Insert(wOut.VID)
	}
	// Outputs to the chain in transactions already on the memDAG but not committed in the branch:
	// the listener sees only transactions attached after it was registered, and a tag-along
	// addressed to this sequencer is taken by no other, so one that arrived before the start would
	// wait for its sender's reclaim
	for _, vid := range b.Vertices() {
		if !vid.IsBranchTransaction() && vid.GetTxStatus() != vertex.Bad && producesOutputFor(vid, cid) {
			loadedTxs.Insert(vid)
		}
	}
	// post a new tx event for each transaction
	for vid := range loadedTxs {
		b.PostEventNewTransaction(vid)
	}
	return nil
}

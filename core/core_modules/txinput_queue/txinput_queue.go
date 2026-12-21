package txinput_queue

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/core_modules"
	"github.com/lunfardo314/proxima/core/core_modules/branches"
	"github.com/lunfardo314/proxima/core/memdag"
	"github.com/lunfardo314/proxima/core/txmetadata"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/blocklist"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/ingate"
	"github.com/prometheus/client_golang/prometheus"
)

// TxInputQueue is the consolidated transaction input module.
// It handles dedup, parsing, stage-2 validation (signature, sender pace),
// persistence, gossip, rate-control gating, and attachment — all in one queue.

type (
	environment interface {
		global.NodeGlobal
		SelfPeerID() peer.ID
		GetLatestReliableBranch() (ret *multistate.BranchData)
		// LRBStateReader returns the state reader of the latest reliable branch, nil when there is none
		LRBStateReader() multistate.IndexedStateReader
		Branches() *branches.Branches
		GossipTxBytesToPeers(txBytes []byte, txid base.TransactionID, except ...peer.ID)
		PushTxBytesToDAGStores(txBytes []byte, txid base.TransactionID, except peer.ID)
		MustPersistTxBytes(tx *transaction.Transaction)
		CheckTxSenderConfig() (checkSeq, checkNonSeq bool)
		MaxConcurrentAttachers() int
		GetOwnSequencerID() *base.ChainID
		AttachFun() func(tx *transaction.Transaction, opts ...attacher.AttachTxOption)
		EvidenceNumberOfTxDependencies(n int)
		// EvidenceValidTxFromPeer records peer activity only after the transaction
		// parsed and passed the signature check.
		EvidenceValidTxFromPeer(id peer.ID)
		// EvidenceInvalidTxFromPeer lets peering penalize a peer that keeps sending
		// transactions refused at parsing or at the signature check.
		EvidenceInvalidTxFromPeer(id peer.ID)
		// RecordBranchSlotFromPeers bumps the high-water mark of branch slots heard
		// from peers. It is the forward-sync anchor.
		RecordBranchSlotFromPeers(slot uint32)
		PostEventNewMiningTx(txid base.TransactionID, txBytes []byte)
		GetVertex(txid base.TransactionID) *vertex.WrappedTx
	}

	Input struct {
		Cmd byte
		// PrefixTxID a prefix of transaction bytes received with CmdFromPeer, otherwise uninterpreted.
		// Should not be trusted. used only for gossip optimization and consistency checking
		// Real txid is calculated during base validation
		PrefixTxID base.TransactionID
		TxBytes    []byte
		TxMetaData *txmetadata.TransactionMetadata
		FromPeer   peer.ID
	}

	seenTimestamps struct {
		sequencer    tsRingBuffer
		nonSequencer tsRingBuffer
	}

	tsRingBuffer struct {
		timestamps [keepTimestamps]int64
		counter    byte
	}

	TxInputQueue struct {
		environment
		*core_modules.CoreModule[Input]
		inGate       *ingate.Gate[base.TransactionID]
		sendersMutex sync.Mutex
		txSenders    map[base.HolderID]*seenTimestamps
		// the pace records of sequencer transactions whose signer controls the chain, by chain: a
		// sequencer is its chain, and its controller key may change at any transition (library upgrade 9)
		seqSenders map[base.ChainID]*seenTimestamps
		// seqAdmitted holds the sequencer transactions admitted as their signer's own chain, with that
		// chain: their outputs may serve as the next milestone's predecessor before the vertex is
		// validated, as a new controller's back-to-back milestones need
		seqAdmitted map[base.TransactionID]base.ChainID
		// sender pace config
		checkSeq    bool
		checkNonSeq bool
		// deadlock prevention: latest attached sequencer tx timestamp (attacher-cap rate control)
		latestAttachedTimestamp atomic.Int64
		// attachGateMutex serializes the final attacher-cap check with starting the
		// attacher. A transaction whose timestamp is ahead of the clock is admitted now
		// and attached later; many can reach the attach point together, so without this
		// lock they would all pass the cap against the same attacher count.
		attachGateMutex sync.Mutex
		// slot of the last early mine transit the operator was warned about
		earlyMineWarnedSlot uint32
		// transactions refused at parsing, reported at most once per parseFailureReportPeriod
		parseFailures parseFailures
		// mine solutions admitted unsolicited, by signer, predecessor and VRF output, with
		// their slot for pruning: later copies of one solution are dropped
		mineSolutionsMutex sync.Mutex
		mineSolutions      map[string]uint32
		mineSolutionsSlot  uint32
		// mine outputs produced by transits this node validated at ingress, with their
		// bytes: a later transit spending one is validated against it
		mineOutputsMutex sync.Mutex
		mineOutputs      map[base.OutputID][]byte
		mineOutputsSlot  uint32
		// the best validated transit-hash transit seen per predecessor, by
		// MineSolutionKey: only a strict improvement on it goes further
		mineBestMutex sync.Mutex
		mineBest      map[base.OutputID][]byte
		mineBestSlot  uint32
		// unsolicited branches admitted, by chain and slot: one per chain and slot passes
		branchesMutex sync.Mutex
		branchesSeen  map[chainSlot]struct{}
		branchesSlot  uint32
		// the clock slot in which an unverified branch was last admitted while this node lags
		unverifiedBranchSlot uint32
		// metrics
		metrics
	}

	metrics struct {
		inputTxCounter        prometheus.Counter
		pulledTxCounter       prometheus.Counter
		filterHitCounter      prometheus.Counter
		nonSequencerTxCounter prometheus.Counter
		txBytesSizeReceived   prometheus.Gauge
		gossipedCounter       prometheus.Counter
		parseFailedCounter    prometheus.Counter
	}

	chainSlot struct {
		chainID base.ChainID
		slot    uint32
	}

	// parseFailures accumulates the transactions refused at parsing between two warnings
	parseFailures struct {
		mutex      sync.Mutex
		lastReport time.Time
		count      int
		bySource   map[string]int
		lastErr    string
	}
)

const (
	CmdFromPeer = byte(iota)
	CmdFromAPI
)

const (
	Name = "txInputQueue"

	inGateBlackListTTLSlots = 60 // 10 min
	cleanIfExceeds          = 10_000
	inGateMaxSize           = 200_000
	blackListCleanupPeriod  = 10 * time.Second
	recreateMapPeriod       = time.Minute

	// sender pace constants (from txsenders)
	senderCleanupPeriod       = 10 * time.Second
	senderCleanupHorizonTicks = 360 * 127
	senderRebuildMapPeriod    = 5 * time.Minute
	keepTimestamps            = 4
	concentrationTolerance    = 1
	// oldNonSeqSlots is the age, about a day, past which an unsolicited non-sequencer transaction is dropped
	oldNonSeqSlots = 8740

	// branchAttacherHeadroom is the most branch attachers admitted above the cap. A
	// branch must be able to re-pull a predecessor an abandoned attacher left behind,
	// but branches are pace-exempt and may come from an unknown holder, so a small
	// fixed headroom keeps a flood of throwaway-key branches from growing attachers
	// without bound.
	branchAttacherHeadroom = 4

	// a sender on another transaction version is refused at parsing, every transaction of it;
	// one warning per period sums them up
	parseFailureReportPeriod = 10 * time.Second
)

func init() {
	util.Assertf(concentrationTolerance <= keepTimestamps, "wrong constants: expected concentrationTolerance <= keepTimestamps")
}

// PolicyRefusedTx returns an error when the transaction ID was refused by the blocklist
// within the in-gate TTL. Every copy of the ID fails the same policy.
func (q *TxInputQueue) PolicyRefusedTx(txid base.TransactionID) error {
	if q.inGate.IsRefused(txid) {
		return fmt.Errorf("%w: transaction %s refused earlier", blocklist.ErrFrozen, txid.StringShort())
	}
	return nil
}

func New(env environment) *TxInputQueue {
	ret := &TxInputQueue{
		environment:   env,
		inGate:        ingate.New[base.TransactionID](inGateBlackListTTLSlots*ledger.L(0).SlotDuration(), cleanIfExceeds, inGateMaxSize),
		txSenders:     make(map[base.HolderID]*seenTimestamps),
		seqSenders:    make(map[base.ChainID]*seenTimestamps),
		seqAdmitted:   make(map[base.TransactionID]base.ChainID),
		mineSolutions: make(map[string]uint32),
		mineOutputs:   make(map[base.OutputID][]byte),
		mineBest:      make(map[base.OutputID][]byte),
		branchesSeen:  make(map[chainSlot]struct{}),
	}
	ret.checkSeq, ret.checkNonSeq = env.CheckTxSenderConfig()
	ret.CoreModule = core_modules.New[Input](env, Name, ret.consume)
	ret.CoreModule.Start()

	// inGate maintenance
	ret.RepeatInBackground(Name+"_inGateCleanup", blackListCleanupPeriod, func() bool {
		ret.inGate.Purge()
		return true
	})
	ret.RepeatInBackground(Name+"_recreateMap", recreateMapPeriod, func() bool {
		ret.inGate.RecreateMap()
		return true
	})

	// sender map maintenance
	ret.RepeatInBackground(Name+"_senderCleanup", senderCleanupPeriod, func() bool {
		ret.cleanupSenders()
		return true
	})
	ret.RepeatInBackground(Name+"_senderRebuildMap", senderRebuildMapPeriod, func() bool {
		ret.sendersMutex.Lock()
		ret.txSenders = maps.Clone(ret.txSenders)
		ret.seqSenders = maps.Clone(ret.seqSenders)
		ret.seqAdmitted = maps.Clone(ret.seqAdmitted)
		ret.sendersMutex.Unlock()
		return true
	})

	ret.registerMetrics()
	return ret
}

func (q *TxInputQueue) consume(inp Input) {
	q.inputTxCounter.Inc()
	q.txBytesSizeReceived.Set(float64(len(inp.TxBytes)))

	switch inp.Cmd {
	case CmdFromPeer:
		q.fromPeer(&inp)
	case CmdFromAPI:
		q.fromAPI(&inp)
	default:
		q.Log().Fatalf("TxInputQueue: wrong cmd")
	}
}

// lateSeqLogged bounds the log lines about unsolicited sequencer transactions older than
// lateSeqLogSlots that pass the age gate above. A restarted node has been seen attaching thousands of
// confirmed milestones of the last minutes; the lines say whether gossip brought the first of them.
var lateSeqLogged atomic.Int32

const (
	maxLateSeqLogged = 100
	lateSeqLogSlots  = 8
)

func (q *TxInputQueue) evidenceLateSeq(inp *Input) {
	q.IncCounter("late_seq")
	if lateSeqLogged.Add(1) <= maxLateSeqLogged {
		q.Log().Warnf("[late seq] %s, %d slots old, unsolicited from peer %s",
			inp.PrefixTxID.StringShort(), ledger.TimeNow().Slot-inp.PrefixTxID.Slot(), inp.FromPeer.ShortString())
	}
}

// fromPeer handles transactions received from P2P gossip.
func (q *TxInputQueue) fromPeer(inp *Input) {
	// A sequencer transaction older than the memDAG ledger TTL brings no news: it is committed or
	// orphaned, and a past cone that still needs it pulls it. Its own past is already pruned by then,
	// so attaching it unsolicited would re-attach the retained vertices of its past cone, each with its
	// own attacher. Dropped before dedup, persist and gossip, so it goes no further than the first node.
	if inp.PrefixTxID.IsSequencerTransaction() &&
		inp.PrefixTxID.Slot()+memdag.VertexLedgerTTLSlots() < ledger.TimeNow().Slot &&
		!q.inGate.WasPulled(inp.PrefixTxID) {
		q.IncCounter("old_seq_drop")
		return
	}
	// The time bound on the unparsed prefix: a transaction too far in the future costs neither a
	// parse nor a dedup entry. processValidated checks the real txid again.
	if global.TooFarInFuture(inp.PrefixTxID.Timestamp()) {
		q.dropFutureTx(inp.PrefixTxID, inp.FromPeer)
		return
	}
	// dedup check using message prefix
	pass, wanted := q.inGate.CheckPass(inp.PrefixTxID)
	if !pass {
		q.filterHitCounter.Inc()
		return
	}
	if !wanted && inp.PrefixTxID.IsSequencerTransaction() && inp.PrefixTxID.Slot()+lateSeqLogSlots < ledger.TimeNow().Slot {
		q.evidenceLateSeq(inp)
	}
	// parse (stage 1)
	tx, err := transaction.Parse(inp.TxBytes)
	if err != nil {
		q.inGate.Unsee(inp.PrefixTxID)
		q.evidenceParseFailure("peer "+inp.FromPeer.ShortString(), err)
		// A peer on another transaction version fails here on every transaction.
		// Let peering penalize one that keeps doing it; a single mismatch is noise.
		if errors.Is(err, transaction.ErrTxVersionMismatch) {
			q.EvidenceInvalidTxFromPeer(inp.FromPeer)
		}
		return
	}
	// consistency check: message prefix must match real txid
	if tx.ID() != inp.PrefixTxID {
		q.inGate.Unsee(inp.PrefixTxID)
		q.Log().Warnf("TxInputQueue: tx message prefix (%s) != real txid (%s). Transaction IGNORED", inp.PrefixTxID.String(), tx.IDString())
		return
	}

	metaData := inp.TxMetaData
	if metaData == nil {
		metaData = new(txmetadata.TransactionMetadata)
	}
	if wanted {
		metaData.SourceTypeNonPersistent = txmetadata.SourceTypePulled
	}
	if inp.FromPeer == q.SelfPeerID() {
		q.LogTx(time.Now(), "received from sequencer", inp.PrefixTxID)
	} else {
		q.LogTx(time.Now(), fmt.Sprintf("received from peer %s", inp.FromPeer), inp.PrefixTxID)
	}

	q.processValidated(tx, metaData, inp.FromPeer, wanted)
}

// fromAPI handles transactions received from the API.
func (q *TxInputQueue) fromAPI(inp *Input) {
	from := txmetadata.SourceTypeAPI
	if inp.TxMetaData != nil {
		from = inp.TxMetaData.SourceTypeNonPersistent
	}
	tx, err := transaction.Parse(inp.TxBytes)
	if err != nil {
		q.evidenceParseFailure("API ("+from.String()+")", err)
		return
	}
	txid := tx.ID()
	pass, _ := q.inGate.CheckPass(txid)
	if !pass {
		q.filterHitCounter.Inc()
		return
	}
	q.LogTx(time.Now(), "received from API", txid)

	meta := &txmetadata.TransactionMetadata{
		SourceTypeNonPersistent: txmetadata.SourceTypeAPI,
	}
	if inp.TxMetaData != nil {
		meta.TxBytesReceived = inp.TxMetaData.TxBytesReceived
	}
	q.processValidated(tx, meta, "", false)
}

// processValidated runs stage-2 validation, persists, gossips, and decides attach/drop.
// This consolidates the former txsenders → attachTx → seq_attach/nonseq_attach pipeline.
func (q *TxInputQueue) processValidated(tx *transaction.Transaction, meta *txmetadata.TransactionMetadata, fromPeer peer.ID, wanted bool) {
	txid := tx.ID()

	// --- time bound, every source ---
	// Before anything reads the timestamp as a clock time, records it, persists or relays it.
	// Forgotten by the in-gate, so a copy pulled once the clock has advanced passes.
	if global.TooFarInFuture(tx.Timestamp()) {
		q.inGate.Unsee(txid)
		q.dropFutureTx(txid, fromPeer)
		return
	}

	// --- fair-launch mine proof-of-work floor (spam gate) ---
	// A mining-shaped transaction is exempt from the unknown-sender pace gate
	// (a fresh miner's holder is legitimately not yet known on the ledger), so
	// without this an attacker can flood valid-signature junk shaped like a mine
	// transit (throwaway key, fabricated input) that gets persisted to the
	// append-only txstore and gossiped before full validation. Require at least
	// the mine floor difficulty of proof-of-work here, before persist/gossip and
	// the miner fan-out. Every genuine transit satisfies K >= floor, so this
	// never rejects a valid transit; it only sheds the cheapest junk. The
	// authoritative, live-difficulty PoW check stays in the mineLock constraint
	// at full validation (this cannot enforce the live retargeted difficulty: a
	// lagging node may not hold the exact predecessor it is computed against).
	if !wanted && tx.IsMiningTransaction() {
		// Quiet start: the mineLock refuses any transit stamped before the start
		// slot, but that verdict comes at full validation, after persist and
		// gossip. Drop an early transit here so a rushing miner's work does not
		// travel the network, and tell the operator who is rushing (once per slot).
		if slot, until := tx.Timestamp().Slot, ledger.L(tx.Timestamp().Slot).DisableMiningUntilSlot; slot < until {
			q.IncCounter("mine_early_drop")
			q.LogTx(time.Now(), fmt.Sprintf("mining tx before the start slot %d -> IGNORED", until), txid)
			if q.earlyMineWarnedSlot != slot {
				q.earlyMineWarnedSlot = slot
				q.Log().Warnf("tx %s: mining tx before the start slot %d (opens %s) -> IGNORED; a miner is rushing the quiet start",
					txid.StringShort(), until, ledger.ClockTime(base.T(until, 0)).UTC().Format(time.DateTime+" UTC"))
			}
			return
		}
		if !mineProofOfWorkMeetsFloor(tx) {
			q.IncCounter("mine_pow_drop")
			q.LogTx(time.Now(), "mining tx below floor proof-of-work -> IGNORED", txid)
			q.WarnTopicf("rate_control", 1, "tx %s: mining tx below floor proof-of-work -> IGNORED", txid.StringShort())
			return
		}
	}

	// --- old unsolicited non-sequencer ---
	// Any past timestamp is valid, and the txstore keeps one store per day of slots: transactions stamped
	// across the history would make it open a store for each of those days. One a past cone needs is
	// pulled and passes.
	if !wanted && !tx.IsSequencerTransaction() && txid.Slot()+oldNonSeqSlots < ledger.TimeNow().Slot {
		q.IncCounter("old_nonseq_drop")
		q.LogTx(time.Now(), fmt.Sprintf("older than %d slots -> IGNORED", oldNonSeqSlots), txid)
		return
	}

	// --- partial context validation (signature etc) ---
	// The transaction ID does not commit to the signature data, so a failure here condemns
	// these bytes, not the ID: anyone can copy a genuine transaction and spoil its signature.
	// The copy is dropped and forgotten by the in-gate, and the ID is not marked BAD, so the
	// genuine transaction still passes when it arrives.
	// Another encoding of the same ID is handled the same way, when unsolicited. A pulled
	// transaction is needed by a past cone in whatever encoding exists: refusing it would
	// leave this node unable to follow a milestone that nodes of other releases accept.
	// The sender is not penalised: a node of an older release relays such a copy in good
	// faith, and counting it would let anyone make this node drop honest peers.
	fromOtherPeer := fromPeer != "" && fromPeer != q.SelfPeerID()
	if !wanted {
		if err := checkCanonicalEncoding(tx); err != nil {
			q.inGate.Unsee(txid)
			msg := fmt.Sprintf("non-canonical encoding (from peer '%s'): %v -> IGNORED", fromPeer, err)
			q.LogTx(time.Now(), msg, txid)
			q.WarnTopicf("rate_control", 1, "tx %s: %s", txid.StringShort(), msg)
			return
		}
	}
	if err := tx.ValidatePartialContext(true); err != nil {
		// A blocklist refusal is node policy: the relaying peer may be honest, a node
		// without the list. No penalty, and the in-gate closes to the ID, which every
		// copy fails the same way, so replies to repeated pulls are not parsed again.
		if errors.Is(err, blocklist.ErrFrozen) {
			q.inGate.Refuse(txid)
			// attachers already waiting for the ID as a dependency fail now, not at their
			// solidification deadline. Only a still virtual, undefined vertex is marked.
			if vid := q.GetVertex(txid); vid != nil {
				vid.UnwrapVirtualTx(func(_ *vertex.VirtualTransaction) {
					if vid.GetTxStatusNoLock() == vertex.Undefined {
						vid.SetFlagsUpNoLock(vertex.FlagVertexTxAttachmentStarted | vertex.FlagVertexTxAttachmentFinished)
						vid.SetTxStatusBadNoLock(err)
					}
				})
			}
			q.IncCounter("blocklist_drop")
			q.Log().Infof("[blocklist] tx %s from peer '%s' refused: %v", txid.StringShort(), fromPeer, err)
			return
		}
		q.inGate.Unsee(txid)
		if fromOtherPeer {
			q.EvidenceInvalidTxFromPeer(fromPeer)
		}
		msg := fmt.Sprintf("failed pre-validation (from peer '%s'): %v -> IGNORED", fromPeer, err)
		q.LogTx(time.Now(), msg, txid)
		q.WarnTopicf("rate_control", 1, "tx %s: %s", txid.StringShort(), msg)
		return
	}
	// --- malformed amounts or stem, every source, before persist and gossip ---
	// The txid commits to the outputs, so every copy is the same: the in-gate keeps its record. The
	// sender is not penalised, since a node of an older release relays such a transaction in good faith.
	if err := attacher.CheckMalformed(tx); err != nil {
		q.IncCounter("malformed_drop")
		msg := fmt.Sprintf("malformed (from peer '%s'): %v -> IGNORED", fromPeer, err)
		q.LogTx(time.Now(), msg, txid)
		q.WarnTopicf("rate_control", 1, "tx %s: %s", txid.StringShort(), msg)
		return
	}
	// --- deposit-exempt outputs carry only what their lock reads, unsolicited non-sequencer ---
	// A tag-along or sendWithDeadline output pays no storage deposit, so extra index values or a chain
	// on it would add to the state for nothing. Node policy, not a ledger rule: a pulled transaction is
	// needed by a past cone and passes. The txid commits to the outputs, so the in-gate keeps its record.
	if !wanted && !tx.IsSequencerTransaction() && !tx.DepositExemptOutputsArePlain() {
		q.IncCounter("exempt_extra_drop")
		msg := fmt.Sprintf("deposit-exempt output carries more than its lock reads (from peer '%s') -> IGNORED", fromPeer)
		q.LogTx(time.Now(), msg, txid)
		q.WarnTopicf("rate_control", 1, "tx %s: %s", txid.StringShort(), msg)
		return
	}
	// --- own attachment cost above the budget, unsolicited non-sequencer ---
	// No valid milestone can bring such a transaction into the state, so it is not stored or gossiped.
	// Reachable since deposit-exempt outputs are weighted in the cost; a pulled one passes, its milestone
	// fails on the budget anyway.
	if !wanted && !tx.IsSequencerTransaction() && tx.AttachmentCost() > tx.Library.AttachmentCostBudget {
		q.IncCounter("over_budget_drop")
		msg := fmt.Sprintf("attachment cost %d exceeds the budget %d (from peer '%s') -> IGNORED", tx.AttachmentCost(), tx.Library.AttachmentCostBudget, fromPeer)
		q.LogTx(time.Now(), msg, txid)
		q.WarnTopicf("rate_control", 1, "tx %s: %s", txid.StringShort(), msg)
		return
	}
	// --- unsolicited branch: its signer controls the chain it claims ---
	// Partial validation reads no input, so a branch on a fabricated chain from a throwaway key costs
	// its sender nothing. A branch counts as its chain's only once its signer is known to control the
	// chain; then one per chain and slot is admitted, since the key holder can sign any number of
	// distinct branches of a slot. An unverified branch goes no further, except one per slot while this
	// node lags: its view may be too old to know the controller, and that branch may be what it needs
	// to catch up. Such a branch is kept and attached, but not relayed, credited or taken as the
	// peers' branch slot. A pulled branch passes: some past cone needs it. The ID stays seen, so
	// repeated copies cost nothing and a later pull still passes.
	unverifiedBranch, priorityBranch := false, false
	if !wanted && tx.IsBranchTransaction() && meta.SourceTypeNonPersistent != txmetadata.SourceTypeSequencer {
		verified, priority := q.admitBranch(tx)
		if !verified {
			if !q.admitUnverifiedBranch() {
				q.IncCounter("branch_unverified_drop")
				q.LogTx(time.Now(), fmt.Sprintf("branch of a chain its signer is not known to control (from peer '%s') -> IGNORED", fromPeer), txid)
				return
			}
			unverifiedBranch = true
		} else if !q.firstBranchOfChainInSlot(tx) {
			q.IncCounter("branch_copy_drop")
			q.LogTx(time.Now(), fmt.Sprintf("another branch of the chain in the slot (from peer '%s') -> IGNORED", fromPeer), txid)
			return
		}
		priorityBranch = priority
	}
	q.inGate.Accept(txid)

	// Count only transactions that parsed and passed the signature check as churn
	// activity. Raw gossip frames include ones refused at parsing, so a peer on an
	// incompatible version could otherwise look active while sending only junk.
	if fromOtherPeer && !unverifiedBranch {
		q.EvidenceValidTxFromPeer(fromPeer)
	}

	// --- stage 2: sender pace control (skip for pulled/wanted txs) ---
	// After the signature check: the pace gate records the timestamp under the sender's key,
	// and a forged copy carrying that key would make the genuine transaction look too close.
	if !wanted && !q.checkSenderPace(tx) {
		return
	}

	// --- one transit per mine solution ---
	// A miner may send one solution as several transits, one per sequencer, so that
	// whichever sequencer includes first holds one. The copies conflict by construction
	// (they spend the same mine output), only one can be included, and each costs the
	// network a full transaction. The first copy of a solution to arrive unsolicited is
	// admitted and later ones are dropped before persist and gossip; an improvement has
	// another VRF output and passes. A pulled copy always passes: some milestone needs
	// it. Checked after the signature, so the signer in the key is genuine and a junk
	// transaction reusing another miner's proof cannot crowd out the miner's own.
	if !wanted && tx.IsMiningTransaction() && !q.firstCopyOfMineSolution(tx) {
		q.IncCounter("mine_copy_drop")
		q.LogTx(time.Now(), "copy of an already received mine solution -> IGNORED", txid)
		return
	}

	// --- mine transit validated at ingress ---
	// The floor gate above reads an unverified proof, and the floor is far below the
	// live difficulty, so floor-passing junk is cheap. An unsolicited transit is
	// therefore validated in full against its predecessor when that predecessor is
	// proven, which holds it to the live difficulty before it is relayed. One whose
	// predecessor is not proven here is kept but neither gossiped nor streamed, so
	// junk on a fabricated input goes no further than the node it was sent to; a
	// milestone that needs it pulls it.
	relay := true
	if !wanted && tx.IsMiningTransaction() {
		valid, known := q.validateMineTransit(tx)
		switch {
		case !known && tx.MineWorkIsTxID():
			// A hash attempt costs microseconds, so junk on a fabricated predecessor is
			// not even stored. Such a transit is needed only once a milestone includes it,
			// and then it is pulled.
			q.IncCounter("mine_unknown_pred")
			q.LogTx(time.Now(), "mining tx with predecessor not proven on this node -> IGNORED", txid)
			return
		case !known:
			relay = false
			q.IncCounter("mine_unknown_pred")
			q.LogTx(time.Now(), "mining tx with predecessor not proven on this node -> not relayed", txid)
		case !valid:
			q.IncCounter("mine_invalid_drop")
			q.LogTx(time.Now(), "invalid mining tx -> IGNORED", txid)
			q.WarnTopicf("rate_control", 1, "tx %s: invalid mining tx -> IGNORED", txid.StringShort())
			return
		case tx.MineWorkIsTxID() && tx.Slot() > ledger.TimeNow().Slot+1:
			// nothing settles it before its slot; it is pulled if a milestone includes it then
			q.IncCounter("mine_too_far_ahead")
			q.LogTx(time.Now(), "mining tx more than one slot ahead -> IGNORED", txid)
			return
		case tx.MineWorkIsTxID() && !q.improvesBestMineTransit(tx.MustInputAt(0), tx.MineSolutionKey(), tx.Slot(), ledger.TimeNow().Slot):
			// Once K is far below the hashrate, honest miners alone find thousands of
			// valid solutions per slot; only one that beats the best already seen can
			// matter, a few per slot.
			q.IncCounter("mine_not_improvement")
			q.LogTx(time.Now(), "mining tx not better than the best known for its predecessor -> IGNORED", txid)
			return
		}
	}

	// record the branch slot for forward-sync anchoring. Only genuine peer branches
	// count: not API submissions (fromPeer == "") and not our own gossiped txs
	// (fromPeer == self), so a lone sequencer never self-triggers forward-sync.
	// Nor a branch past this node's clock, whose inputs are not checked yet: the mark is
	// what peers have, and a genuine branch is recorded once the clock reaches its slot. Nor an
	// unverified branch: one forged branch would hold back every starting sequencer.
	if tx.IsBranchTransaction() && !unverifiedBranch && fromPeer != "" && fromPeer != q.SelfPeerID() && tx.Timestamp().Slot <= ledger.TimeNow().Slot {
		q.RecordBranchSlotFromPeers(tx.Timestamp().Slot)
	}

	q.EvidenceNumberOfTxDependencies(tx.NumInputs() + tx.NumEndorsements())

	if !txid.IsSequencerTransaction() {
		q.nonSequencerTxCounter.Inc()
	}

	// --- persist to txstore ---
	q.MustPersistTxBytes(tx)
	// everything the node keeps goes to its trusted dagstores, pulled transactions included, except
	// back to the peer it came from, and an unverified branch
	if !unverifiedBranch {
		q.PushTxBytesToDAGStores(tx.Bytes(), txid, fromPeer)
	}

	// --- gossip (non-pulled only) ---
	if !wanted && relay && !unverifiedBranch {
		q.GossipTxBytesToPeers(tx.Bytes(), txid, fromPeer)
		q.gossipedCounter.Inc()
	}

	// Stream fair-launch mine-chain transits to subscribed miners. Posted here,
	// after persistence and before the attach gate below: the gate drops
	// unsolicited non-sequencer transactions on a node without a local
	// sequencer, so a later hook would never fire on an access node. The event
	// carries the raw bytes precisely because the transaction is not
	// constraint-validated yet — subscribers verify the mine-chain rules,
	// proof of work included, for themselves.
	if tx.IsMiningTransaction() && relay {
		q.PostEventNewMiningTx(txid, tx.Bytes())
	}

	// --- attach gate decision ---
	pulled := wanted ||
		meta.SourceTypeNonPersistent == txmetadata.SourceTypePulled ||
		meta.SourceTypeNonPersistent == txmetadata.SourceTypeTxStore ||
		// Own sequencer milestones must always attach — they are this node's own backbone
		// and cannot be pulled back if dropped. The local proposer tags them
		// SourceTypeSequencer; that field is non-persistent, so it is never set on
		// peer-gossiped txs (which arrive with no source tag). Without this exemption the
		// branches-only gossip gate (see shouldAttach) would drop our own non-branch
		// milestones. `wanted` stays false, so the milestone is still gossiped to peers.
		meta.SourceTypeNonPersistent == txmetadata.SourceTypeSequencer

	if !q.shouldAttach(tx, pulled, priorityBranch) {
		return
	}

	// --- clock alignment: wait for ledger time before attaching ---
	attachOpts := []attacher.AttachTxOption{
		attacher.WithTransactionMetadata(meta),
		attacher.WithInvokedBy("txInput"),
		attacher.WithEnforceTimestampBeforeRealTime,
	}

	txTime := ledger.ClockTime(txid.Timestamp())
	if time.Until(txTime) <= 0 {
		q.doAttach(tx, attachOpts)
	} else {
		go func() {
			q.IncCounter("wait")
			defer q.DecCounter("wait")

			if !q.ClockCatchUpWithLedgerTime(txid.Timestamp()) {
				return
			}
			q.doAttachDelayed(tx, pulled, priorityBranch, attachOpts)
		}()
	}
}

// doAttach calls _attach. attacher.AttachTransaction refuses a transaction stamped after the
// current ledger time.
func (q *TxInputQueue) doAttach(tx *transaction.Transaction, opts []attacher.AttachTxOption) {
	q.AttachFun()(tx, opts...)
}

// doAttachDelayed attaches a transaction that was admitted before its timestamp and
// released after the clock caught up. Only unsolicited sequencer transactions are
// gated again: at reception the LRB and attacher count may both have been stale, and
// a burst of future-dated branches could otherwise pass on the same count and attach
// together. Holding attachGateMutex across the check and AttachFun makes the count
// advance before the next waiter checks, so the branch headroom stays a real bound.
func (q *TxInputQueue) doAttachDelayed(tx *transaction.Transaction, pulled, priority bool, opts []attacher.AttachTxOption) {
	txid := tx.ID()
	if !pulled && txid.IsSequencerTransaction() {
		q.attachGateMutex.Lock()
		defer q.attachGateMutex.Unlock()
		if !q.shouldAttachSequencer(tx, priority) {
			return
		}
	}
	q.doAttach(tx, opts)
}

// shouldAttach decides whether to attach a transaction or only keep it in the txstore.
// Pulled (solicited) transactions always attach. Unsolicited gossip is subject to the
// resource gates below plus a sync-mode filter: while the node is in sync mode (a forward-sync
// target is pending, global.SyncTargetsPending()), ONLY
// branches are attached. Non-seq and non-branch sequencer milestones feed the sequencer
// backlog / tippool, which are not needed for catch-up — they stay in the txstore and
// are pulled on demand if a branch's past cone requires them. Branches anchor lineage
// and advance committed state, so they keep attaching (subject to the attacher cap).
// See kb/sync_semantics.md §3-§4.
func (q *TxInputQueue) shouldAttach(tx *transaction.Transaction, pulled, priority bool) bool {
	if pulled {
		return true
	}
	txid := tx.ID()

	// snapshot load shedding, non-sequencer transactions only: a snapshot write takes time linear in
	// the state, and dropping sequencer transactions for that long would leave the node behind
	if q.IsSnapshotting() && !txid.IsSequencerTransaction() {
		q.IncCounter("tx_drop")
		return false
	}

	syncing := global.SyncTargetsPending()

	if txid.IsSequencerTransaction() {
		if syncing && !txid.IsBranchTransaction() {
			q.IncCounter("sync_drop")
			return false
		}
		return q.shouldAttachSequencer(tx, priority)
	}
	// non-sequencer
	if syncing {
		q.IncCounter("sync_drop")
		return false
	}
	return q.shouldAttachNonSeq(tx)
}

// shouldAttachSequencer applies the attacher-cap rate control with anti-starvation
// (older txs pass even at the cap). Branches get a small headroom above the cap: they
// are the only traffic that can re-pull a predecessor a stale attacher abandoned, and
// their past-cone recursion is what reaches the depth cap and registers the forward-sync
// target. The headroom is bounded, so branch gossip from throwaway keys cannot spawn
// attachers without limit. A priority branch, of a chain holding the branching minimum, passes the
// cap: there is one per such chain and slot, so their number is bounded by capital.
func (q *TxInputQueue) shouldAttachSequencer(tx *transaction.Transaction, priority bool) bool {
	txid := tx.ID()
	if q.dropStaleBootstrapTx(tx) {
		return false
	}
	txTicks := txid.Timestamp().TicksSinceGenesis()

	// Attachers of milestones already older than the memDAG TTL, and of reattached or revived ones,
	// are catch-up work that this gate never admitted. Outside forward sync they do not count: stuck
	// ones would otherwise hold the cap for a whole TTL and the node would refuse every live milestone.
	nAtt := attacher.NumAttachers()
	if !global.SyncTargetsPending() {
		nAtt -= attacher.NumPastAttachers()
	}
	isBranch := txid.IsBranchTransaction()
	attacherLimit := q.MaxConcurrentAttachers()
	if isBranch {
		attacherLimit += branchAttacherHeadroom
	}
	if nAtt >= attacherLimit && !priority {
		if isBranch || txTicks >= q.latestAttachedTimestamp.Load() {
			q.Tracef("sync", "tx_drop seq %s (branch=%v): att=%d >= limit=%d, txTicks=%d >= latest=%d",
				txid.StringShort, isBranch, nAtt, attacherLimit, txTicks, q.latestAttachedTimestamp.Load())
			q.IncCounter("seq_drop")
			return false
		}
		q.Tracef("sync", "tx_pass seq (older) %s: att=%d >= limit=%d, txTicks=%d < latest=%d",
			txid.StringShort, nAtt, attacherLimit, txTicks, q.latestAttachedTimestamp.Load())
	}

	// Consumers and delayed attachers update this concurrently, so use a CAS loop:
	// a plain load-then-store can overwrite a newer value with an older one.
	for {
		latest := q.latestAttachedTimestamp.Load()
		if txTicks <= latest || q.latestAttachedTimestamp.CompareAndSwap(latest, txTicks) {
			break
		}
	}
	return true
}

// staleBootstrapTx reports whether an unsolicited sequencer transaction is a bootstrap
// transaction this node must not attach: one whose explicit baseline this node does not need,
// because it does not see the network as stuck at the transaction's slot (the same condition
// under which the bootstrap proposer issues one). A bootstrap transaction re-anchors a stuck
// network to a committed state; when this node's LRB shows branches around that slot, the
// sender's LRB is frozen and its transaction would only re-spend a long-committed chain output
// every slot. Such a transaction is ignored, never invalidated: it is valid against its own
// baseline and another sequencer may still consolidate it, in which case the branch's past cone
// pulls it in. Returns the explicit baseline and this node's LRB slot for the log line.
func (q *TxInputQueue) staleBootstrapTx(tx *transaction.Transaction) (baseline base.TransactionID, lrbSlot uint32, stale bool) {
	baseline, isBootstrap := tx.ExplicitBaseline()
	if !isBootstrap {
		return
	}
	lrb := q.Branches().FindLatestReliableBranch()
	if lrb == nil {
		return
	}
	lrbSlot = lrb.Stem.ID.Slot()
	stale = !global.NetworkStuckAt(lrbSlot, tx.Slot())
	return
}

// dropStaleBootstrapTx applies staleBootstrapTx and accounts for the drop.
func (q *TxInputQueue) dropStaleBootstrapTx(tx *transaction.Transaction) bool {
	baseline, lrbSlot, stale := q.staleBootstrapTx(tx)
	if !stale {
		return false
	}
	txid := tx.ID()
	q.IncCounter("bootstrap_drop")
	msg := fmt.Sprintf("bootstrap tx %s of sequencer %s (%s) on explicit baseline %s IGNORED: the network is branching (LRB slot %d)",
		txid.StringShort(), tx.SequencerTransactionData().SequencerID.StringShort(), sequencerName(tx), baseline.StringShort(), lrbSlot)
	q.LogTx(time.Now(), msg, txid)
	q.Log().Warnf("%s", msg)
	return true
}

// sequencerName is the name a sequencer transaction declares in its sequencer output data.
func sequencerName(tx *transaction.Transaction) string {
	if seqData := tx.SequencerTransactionData(); seqData != nil && seqData.SequencerOutputData != nil &&
		seqData.SequencerOutputData.SequencerData != nil {
		return seqData.SequencerOutputData.SequencerData.Name()
	}
	return "(N/A)"
}

// shouldAttachNonSeq decides whether to attach an unsolicited non-sequencer transaction.
// Non-seq transactions don't spawn attacher goroutines, so they're cheap to attach.
//
//   - Access node (no local sequencer): drop all. The access node doesn't issue transactions,
//     it only constructs the DAG from others. Everything it needs can be pulled.
//   - Sequencer node: always attach if tx targets local sequencer (this is the sequencer's
//     mempool — if dropped, it can't be pulled back). Drop all others.
//     The overall non-seq rate is controlled by the sequencer's attachment budget, not by dropping.
func (q *TxInputQueue) shouldAttachNonSeq(tx *transaction.Transaction) bool {
	seqID := q.GetOwnSequencerID()
	if seqID == nil {
		// access node: drop all unsolicited non-seq transactions
		q.IncCounter("nonseq_drop")
		return false
	}
	if tx.HasOutputForSequencer(*seqID) {
		// targets local sequencer — always attach (sequencer mempool)
		return true
	}
	q.IncCounter("nonseq_drop")
	return false
}

// --- sender pace control (absorbed from txsenders) ---

func (q *TxInputQueue) checkSenderPace(tx *transaction.Transaction) bool {
	holderID, err := tx.HolderID()
	if err != nil {
		txLogMsg := fmt.Sprintf("IGNORED: cannot parse holder ID: %v", err)
		q.LogTx(time.Now(), txLogMsg, tx.ID())
		q.Log().Warnf("tx %s: %s -> IGNORED", tx.IDShortString(), txLogMsg)
		return false
	}

	seqID, ownChain := signersChain(tx, holderID, q.knownOutput)
	q.sendersMutex.Lock()
	var seen *seenTimestamps
	if ownChain {
		seen = q.seqSenders[seqID]
	} else {
		seen = q.txSenders[holderID]
	}
	q.sendersMutex.Unlock()

	if seen == nil {
		if !ownChain && !q.isHolderKnownInLRB(holderID, tx.Inputs()) {
			// An unknown sender is ambiguous: it may be spam, or this node may be lagging
			// and not yet have seen the sender funded. Two exemptions resolve it.
			// Mining transactions taking the opening payout option: a fresh miner's
			// holder ID is not yet known on the ledger, and the opening is how it
			// becomes known; the mineLock structure gates the tx. The other options
			// are for miners the ledger knows, so a miner that keeps changing its key
			// is held to the opening, the dearest option (kb/mine_payout_options.md).
			// Branch transactions: the branch gate in processValidated has decided them; one
			// reaching here unverified is the lagging node's catch-up exception.
			if !tx.IsBranchTransaction() && !mineOpeningTx(tx) {
				txLogMsg := fmt.Sprintf("tx sender %s is not known in LRB -> IGNORED", ledger.SigLock(holderID).String())
				q.LogTx(time.Now(), txLogMsg, tx.ID())
				q.WarnTopicf("rate_control", 1, "tx %s : %s", tx.IDShortString(), txLogMsg)
				return false
			}
		}
		seen = &seenTimestamps{}
	}
	if tx.IsMiningTransaction() {
		// A miner improving its own solution for a contested slot submits two transits stamped in the
		// same slot (kb/mine_conflict_rule.md): exempt from the pace, the floor proof-of-work gate bounds
		// them. Not recorded either: a sender on record is not looked up in the LRB again, so a transit
		// on a fabricated predecessor would admit a key the ledger does not know.
		return true
	}

	var pass bool
	txTs := tx.Timestamp()
	lib := ledger.L(txTs.Slot)
	switch {
	case tx.IsBranchTransaction():
		// branches are pace-exempt (the final pre-branch consolidation may land
		// one tick before the branch); mirrors the ledger scanInputs exemption.
		pass = true
	case tx.IsSequencerTransaction():
		pass = !q.checkSeq || seen.sequencer.addTs(txTs.TicksSinceGenesis(), int64(lib.TransactionPaceSequencer))
	default:
		pass = !q.checkNonSeq || seen.nonSequencer.addTs(txTs.TicksSinceGenesis(), int64(lib.TransactionPace))
	}

	q.sendersMutex.Lock()
	if ownChain {
		q.seqSenders[seqID] = seen
		if pass {
			q.seqAdmitted[tx.ID()] = seqID
		}
	} else {
		q.txSenders[holderID] = seen
	}
	q.sendersMutex.Unlock()
	if !pass {
		sender := holderID.String()
		if ownChain {
			sender = "sequencer " + seqID.StringShort()
		}
		txLogMsg := fmt.Sprintf("timestamp is too close to another tx from the same sender %s -> IGNORED", sender)
		q.LogTx(time.Now(), txLogMsg, tx.ID())
		q.WarnTopicf("rate_control", 1, "tx %s: %s", tx.IDShortString(), txLogMsg)
		return false
	}
	return true
}

// isHolderKnownInLRB tells whether the holder owns an output in the LRB state. The inputs of the
// transaction the holder signed are checked first: a sender spends what it owns, so the answer does
// not depend on how many entries others have added under the holder's account.
func (q *TxInputQueue) isHolderKnownInLRB(acc base.HolderID, inputs []base.OutputID) bool {
	rdr := q.LRBStateReader()
	if rdr == nil {
		return true
	}
	return rdr.IsKnownController(ledger.SigLock(acc).ControllerID(), inputs...)
}

// signersChain returns the chain of a sequencer transaction when its signer controls it: the chain
// predecessor the transaction consumes, found by output, is locked to the signer. Such a sender is
// known, and paced by its chain: a sequencer is its chain, and the controller may change at any
// transition (library upgrade 9), so the first milestones of a new controller extend milestones the
// LRB does not hold yet. The chain ID a transaction carries is only a claim until then: taken on its
// word, it would let any key pass as a known sequencer and fill another sequencer's pace record.
func signersChain(tx *transaction.Transaction, holderID base.HolderID, output func(oid base.OutputID, chainID base.ChainID) *ledger.Output) (base.ChainID, bool) {
	sd := tx.SequencerTransactionData()
	if sd == nil {
		return base.ChainID{}, false
	}
	cc := tx.SequencerOutput().Output.ChainConstraint()
	if cc == nil || cc.IsOrigin() {
		return base.ChainID{}, false
	}
	predID, err := tx.InputAt(cc.PredecessorInputIndex)
	if err != nil {
		return base.ChainID{}, false
	}
	pred := output(predID, sd.SequencerID)
	if pred == nil {
		return base.ChainID{}, false
	}
	// the predecessor must be an output of the chain the transaction claims, under the signer's sigLock:
	// partial validation checks neither, so both the chain ID and the predecessor are only claims
	pcc := pred.ChainConstraint()
	if pcc == nil {
		return base.ChainID{}, false
	}
	predChainID := pcc.ChainID
	if pcc.IsOrigin() {
		predChainID = base.MakeOriginChainID(predID)
	}
	if predChainID != sd.SequencerID || !lockedToHolder(pred, holderID) {
		return base.ChainID{}, false
	}
	return sd.SequencerID, true
}

// lockedToHolder reports whether the output is under the holder's sigLock
func lockedToHolder(o *ledger.Output, holderID base.HolderID) bool {
	lock := o.Lock()
	return lock.Name() == ledger.SigLockName && bytes.Equal(lock.IndexValues()[0], ledger.SigLock(holderID).ControllerID())
}

// admitBranch reports whether the branch's signer controls the chain it claims: by its predecessor,
// as signersChain finds it, or by the chain's output in the LRB state. The second covers a branch
// arriving before its predecessor milestone, which the LRB never holds. A verified branch has
// priority at the attacher cap when it is of the current or the previous slot and its chain holds
// the branching minimum in the LRB state.
func (q *TxInputQueue) admitBranch(tx *transaction.Transaction) (verified, priority bool) {
	holderID, err := tx.HolderID()
	if err != nil {
		return false, false
	}
	_, verified = signersChain(tx, holderID, q.knownOutput)
	var lrbOut *ledger.Output
	if rdr := q.LRBStateReader(); rdr != nil {
		if od, err := rdr.GetUTXOForChainID(tx.SequencerTransactionData().SequencerID); err == nil {
			lrbOut, _ = ledger.OutputFromBytes(od.Data)
		}
	}
	if lrbOut == nil {
		return verified, false
	}
	verified = verified || lockedToHolder(lrbOut, holderID)
	priority = verified && tx.Slot()+1 >= ledger.TimeNow().Slot && lrbOut.TokenBalance() >= ledger.L(tx.Slot()).MinSequencerBalance
	return
}

// firstBranchOfChainInSlot records the slot of a verified unsolicited branch under its chain and
// reports whether it is the first of that chain in that slot. Records older than the memDAG ledger TTL
// are pruned: an unsolicited sequencer transaction that old is dropped on arrival anyway.
func (q *TxInputQueue) firstBranchOfChainInSlot(tx *transaction.Transaction) bool {
	key := chainSlot{chainID: tx.SequencerTransactionData().SequencerID, slot: tx.Slot()}

	q.branchesMutex.Lock()
	defer q.branchesMutex.Unlock()

	if _, seen := q.branchesSeen[key]; seen {
		return false
	}
	q.branchesSeen[key] = struct{}{}
	if key.slot > q.branchesSlot {
		q.branchesSlot = key.slot
		for k := range q.branchesSeen {
			if k.slot+memdag.VertexLedgerTTLSlots() < key.slot {
				delete(q.branchesSeen, k)
			}
		}
	}
	return true
}

// admitUnverifiedBranch reports whether an unverified branch may go on: only while this node lags,
// its LRB at least global.BootstrapLRBLagSlots behind the clock or absent, the same test by which it
// sees the network as stuck, and then one per clock slot.
func (q *TxInputQueue) admitUnverifiedBranch() bool {
	nowSlot := ledger.TimeNow().Slot
	if lrb := q.GetLatestReliableBranch(); lrb != nil && !global.NetworkStuckAt(lrb.Stem.ID.Slot(), nowSlot) {
		return false
	}
	q.branchesMutex.Lock()
	defer q.branchesMutex.Unlock()

	if q.unverifiedBranchSlot == nowSlot {
		return false
	}
	q.unverifiedBranchSlot = nowSlot
	return true
}

// knownOutput finds an output of chainID's predecessor that can be trusted before full validation: in
// the memDAG on a vertex validated GOOD or on a transaction this queue admitted as chainID's own,
// else in the LRB state; nil when in none. A vertex enters the memDAG before it is validated and a
// BAD one lingers, so an output read from any vertex would be whatever its sender wrote.
func (q *TxInputQueue) knownOutput(oid base.OutputID, chainID base.ChainID) *ledger.Output {
	if vid := q.GetVertex(oid.TransactionID()); vid != nil {
		q.sendersMutex.Lock()
		admitted, found := q.seqAdmitted[oid.TransactionID()]
		q.sendersMutex.Unlock()
		if vid.GetTxStatus() == vertex.Good || found && admitted == chainID {
			if o, err := vid.OutputAt(oid.Index()); err == nil && o != nil {
				return o
			}
		}
	}
	rdr := q.LRBStateReader()
	if rdr == nil {
		return nil
	}
	odata, found := rdr.GetUTXO(oid)
	if !found {
		return nil
	}
	o, err := ledger.OutputFromBytes(odata)
	if err != nil {
		return nil
	}
	return o
}

func (q *TxInputQueue) cleanupSenders() {
	if ledger.IsReset() {
		return
	}
	nowTicks := ledger.TimeNow().TicksSinceGenesis()
	if nowTicks < senderCleanupHorizonTicks {
		return
	}
	q.sendersMutex.Lock()
	defer q.sendersMutex.Unlock()

	stale := func(timestamps *seenTimestamps) bool {
		return timestamps.sequencer.lastestTicksSinceGenesis() < nowTicks-senderCleanupHorizonTicks &&
			timestamps.nonSequencer.lastestTicksSinceGenesis() < nowTicks-senderCleanupHorizonTicks
	}
	maps.DeleteFunc(q.txSenders, func(_ base.HolderID, timestamps *seenTimestamps) bool { return stale(timestamps) })
	maps.DeleteFunc(q.seqSenders, func(_ base.ChainID, timestamps *seenTimestamps) bool { return stale(timestamps) })
	maps.DeleteFunc(q.seqAdmitted, func(txid base.TransactionID, _ base.ChainID) bool {
		return int64(txid.Timestamp().TicksSinceGenesis()) < int64(nowTicks)-senderCleanupHorizonTicks
	})
}

// dropFutureTx reports a transaction refused by global.TooFarInFuture. It is not marked BAD.
func (q *TxInputQueue) dropFutureTx(txid base.TransactionID, fromPeer peer.ID) {
	q.IncCounter("future_drop")
	msg := fmt.Sprintf("more than %d slots in the future (from peer '%s') -> IGNORED", global.MaxSlotsInTheFuture, fromPeer)
	q.LogTx(time.Now(), msg, txid)
	q.WarnTopicf("rate_control", 1, "tx %s: %s", txid.StringShort(), msg)
}

// mineSolutionSlots is how long a solution is remembered: the tag-along window, within
// which a transit can still be included
const mineSolutionSlots = 32

// firstCopyOfMineSolution records the solution a mine transit carries and reports
// whether it is the first transit seen with it: same signer, same predecessor, same
// VRF output. A transit whose VRF output cannot be read is let through to validation.
func (q *TxInputQueue) firstCopyOfMineSolution(tx *transaction.Transaction) bool {
	if tx.MineWorkIsTxID() {
		// the solution is the transaction itself, already deduplicated by its ID
		return true
	}
	beta, ok := tx.MineVRFOutput()
	if !ok {
		return true
	}
	holderID, err := tx.HolderID()
	if err != nil {
		return true
	}
	pred := tx.MustInputAt(0)
	key := string(holderID[:]) + string(pred[:]) + string(beta)
	slot := tx.Slot()

	q.mineSolutionsMutex.Lock()
	defer q.mineSolutionsMutex.Unlock()

	if _, seen := q.mineSolutions[key]; seen {
		return false
	}
	q.mineSolutions[key] = slot
	if slot > q.mineSolutionsSlot {
		q.mineSolutionsSlot = slot
		for k, sl := range q.mineSolutions {
			if sl+mineSolutionSlots < slot {
				delete(q.mineSolutions, k)
			}
		}
	}
	return true
}

// validateMineTransit validates a mine transit in full against the output it
// spends, and requires its successor to be plain (MineSuccessorIsPlain). known is
// false when that output is not proven on this node; valid then says nothing. A
// valid transit's mine output is remembered for its successors.
func (q *TxInputQueue) validateMineTransit(tx *transaction.Transaction) (valid, known bool) {
	pred := tx.MustInputAt(0)
	predBytes, known := q.provenMineOutput(pred)
	if !known {
		return false, false
	}
	if !tx.MineSuccessorIsPlain() || validateAgainst(tx, predBytes) != nil {
		return false, true
	}
	q.addMineOutput(tx.OutputID(0), tx.MustOutputDataAt(0), tx.Slot())
	return true, true
}

// validateAgainst validates a single-input transaction in full context, its input
// being predBytes. It works on a fresh parse: the full context must not stay on the
// transaction being attached.
func validateAgainst(tx *transaction.Transaction, predBytes []byte) error {
	vtx, err := transaction.Parse(tx.Bytes())
	if err != nil {
		return err
	}
	pred := tx.MustInputAt(0)
	err = vtx.SetFullContextWithFetch(func(oid base.OutputID) ([]byte, bool) {
		return predBytes, oid == pred
	})
	if err != nil {
		return err
	}
	return vtx.ValidateFullContext()
}

// mineLateInclusionSlots is how far before the latest reliable branch a mine output not
// yet in its state is still vouched for: a transit included a slot or two late is spent
// by the next transits while the branch state does not hold it yet.
const mineLateInclusionSlots = 4

// provenMineOutput returns the bytes of a mine output this node can vouch for: one
// in the latest reliable branch state, or one produced by a transit this node
// validated, at ingress or in the memDAG, newer than that branch or at most
// mineLateInclusionSlots before it. Spending anything older is a conflict in the
// branch's lineage, and the pace relief of a long gap would lower the required
// difficulty toward the floor.
func (q *TxInputQueue) provenMineOutput(oid base.OutputID) ([]byte, bool) {
	lrb := q.GetLatestReliableBranch()
	if lrb == nil {
		return nil, false
	}
	lrbID := lrb.TxID()
	if data, ok := q.Branches().GetStateReaderForTheBranch(lrbID).GetUTXO(oid); ok {
		return data, true
	}
	// by timestamp, not slot: the branch opens its slot, and the transit settled later in
	// that slot is the one the next transits spend
	if !oid.Timestamp().After(lrbID.Timestamp()) && oid.Slot()+mineLateInclusionSlots < lrbID.Slot() {
		return nil, false
	}
	q.mineOutputsMutex.Lock()
	data, ok := q.mineOutputs[oid]
	q.mineOutputsMutex.Unlock()
	if ok {
		return data, true
	}
	vid := q.GetVertex(oid.TransactionID())
	if vid == nil {
		return nil, false
	}
	fromTx := func(tx *transaction.Transaction) {
		if vid.FlagsUpNoLock(vertex.FlagVertexConstraintsValid) && vid.GetTxStatusNoLock() != vertex.Bad &&
			int(oid.Index()) < tx.NumProducedOutputs() {
			data, ok = tx.MustOutputDataAt(oid.Index()), true
		}
	}
	vid.RUnwrap(vertex.UnwrapOptions{
		Vertex:         func(v *vertex.Vertex) { fromTx(v.Transaction) },
		DetachedVertex: func(v *vertex.DetachedVertex) { fromTx(v.Transaction) },
	})
	return data, ok
}

// improvesBestMineTransit reports whether a validated transit spending pred, with its
// MineSolutionKey key and slot, goes further, and if so records it. A transit passes when it
// ranks before the best one seen for pred in the canonical order of kb/mine_conflict_rule.md
// (the key starts with the slot, so an older slot always wins). A later slot starts a new
// contest only once the best one's slot has passed unsettled at nowSlot.
func (q *TxInputQueue) improvesBestMineTransit(pred base.OutputID, key []byte, slot, nowSlot uint32) bool {
	q.mineBestMutex.Lock()
	defer q.mineBestMutex.Unlock()

	if best, ok := q.mineBest[pred]; ok {
		bestSlot := binary.BigEndian.Uint32(best[:4]) // MineSolutionKey starts with the slot
		newContest := slot > bestSlot && bestSlot < nowSlot
		if !newContest && bytes.Compare(key, best) >= 0 {
			return false
		}
	}
	q.mineBest[pred] = key
	if slot > q.mineBestSlot {
		q.mineBestSlot = slot
		for id := range q.mineBest {
			if id.Slot()+mineSolutionSlots < slot {
				delete(q.mineBest, id)
			}
		}
	}
	return true
}

// addMineOutput remembers a validated mine output for mineSolutionSlots
func (q *TxInputQueue) addMineOutput(oid base.OutputID, data []byte, slot uint32) {
	q.mineOutputsMutex.Lock()
	defer q.mineOutputsMutex.Unlock()

	q.mineOutputs[oid] = data
	if slot > q.mineOutputsSlot {
		q.mineOutputsSlot = slot
		for id := range q.mineOutputs {
			if id.Slot()+mineSolutionSlots < slot {
				delete(q.mineOutputs, id)
			}
		}
	}
}

// The size limits of a transaction-hash transit that may come from a holder unknown
// to the ledger: the reference template is about 600 bytes with 2 outputs, and a pool
// paying its workers directly needs a few dozen outputs.
const (
	maxExemptMineTransitBytes   = 8192
	maxExemptMineTransitOutputs = 32
)

// mineOpeningTx reports whether tx is a mining transaction a holder unknown to the
// ledger may send: one taking the opening payout option, or, with transaction-hash
// work, any transit within the size limits, since a new miner has no funds and no
// payout is priced.
func mineOpeningTx(tx *transaction.Transaction) bool {
	if !tx.IsMiningTransaction() {
		return false
	}
	if tx.MineWorkIsTxID() {
		return len(tx.Bytes()) <= maxExemptMineTransitBytes && tx.NumProducedOutputs() <= maxExemptMineTransitOutputs
	}
	option, ok := tx.MinePayoutOption()
	return ok && option == txbuildercore.MinePayoutOpening
}

// mineProofOfWorkMeetsFloor reports whether a mining-shaped transaction carries
// at least the mine floor difficulty of proof-of-work: the VRF output value the
// covenant tests (tx.MineProofOfWork64) has its low `floor` bits zero. The
// proof is decoded, not verified: the gate needs no ledger state and sheds
// zero-work junk before persist/gossip. The constraint's required difficulty K
// is always >= the floor, so a genuine transit always passes; the authoritative
// vrfVerify at the live K runs at full validation.
func mineProofOfWorkMeetsFloor(tx *transaction.Transaction) bool {
	floor := ledger.L(tx.Timestamp().Slot).MineFloorDifficulty
	if floor == 0 {
		return true
	}
	v, ok := tx.MineProofOfWork64()
	return ok && minePoWMeetsK(v, floor)
}

// minePoWMeetsK mirrors _minePoWOK in def/lock_mine.easyfl
// (equal(lshift64(rshift64($0,$1),$1), $0)): zeroing the low k bits of v leaves
// it unchanged exactly when those bits were already zero. A shift count >= 64
// yields 0, matching easyfl's rshift64/lshift64 convention (the mine difficulty
// is capped well below 64).
func minePoWMeetsK(v, k uint64) bool {
	return (v>>k)<<k == v
}

// --- ring buffer for sender pace (absorbed from txsenders) ---

func (t *tsRingBuffer) addTs(ticksSinceGenesis, minAllowedDiff int64) (pass bool) {
	n := 0
	for _, ticks := range t.timestamps {
		if util.Abs(ticksSinceGenesis-ticks) < minAllowedDiff {
			n++
		}
		if n >= concentrationTolerance {
			break
		}
	}
	t.timestamps[t.counter] = ticksSinceGenesis
	t.counter = (t.counter + 1) % byte(keepTimestamps)
	return n < concentrationTolerance
}

func (t *tsRingBuffer) lastestTicksSinceGenesis() (ret int64) {
	for _, ticks := range t.timestamps {
		if ticks > ret {
			ret = ticks
		}
	}
	return
}

// evidenceParseFailure counts a transaction refused at parsing and warns at most once per
// parseFailureReportPeriod, naming how many were refused since the last warning, from which
// sources, and the latest error. Without the source a refused transaction cannot be traced: it
// has no ID or sender before it parses.
func (q *TxInputQueue) evidenceParseFailure(source string, err error) {
	q.parseFailedCounter.Inc()

	f := &q.parseFailures
	f.mutex.Lock()
	if f.bySource == nil {
		f.bySource = make(map[string]int)
	}
	f.count++
	f.bySource[source]++
	f.lastErr = err.Error()
	if time.Since(f.lastReport) < parseFailureReportPeriod {
		f.mutex.Unlock()
		return
	}
	count, lastErr := f.count, f.lastErr
	sources := make([]string, 0, len(f.bySource))
	for src, n := range f.bySource {
		sources = append(sources, fmt.Sprintf("%s: %d", src, n))
	}
	slices.Sort(sources)
	f.count, f.bySource, f.lastReport = 0, make(map[string]int), time.Now()
	f.mutex.Unlock()

	q.Log().Warnf("TxInputQueue: %d transaction(s) refused at parsing since the last report (%s); latest: %s",
		count, strings.Join(sources, ", "), lastErr)
}

// --- metrics ---

func (q *TxInputQueue) registerMetrics() {
	q.inputTxCounter = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_txInputQueue_in",
		Help: "input queue counter",
	})
	q.pulledTxCounter = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_txInputQueue_pulled",
		Help: "number of pulled transactions",
	})
	q.filterHitCounter = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_txInputQueue_repeating",
		Help: "number of transactions rejected by the inGate as already seen",
	})
	q.nonSequencerTxCounter = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_txInputQueue_nonSequencer",
		Help: "number of non-sequencer transactions",
	})
	q.txBytesSizeReceived = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_txInputQueue_txBytesSize",
		Help: "size of the received transaction bytes",
	})
	q.gossipedCounter = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_txInputQueue_gossiped",
		Help: "number of gossiped",
	})
	q.parseFailedCounter = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_txInputQueue_parseFailed",
		Help: "number of transactions refused at parsing, e.g. on another transaction version",
	})

	q.MetricsRegistry().MustRegister(
		q.inputTxCounter,
		q.pulledTxCounter,
		q.filterHitCounter,
		q.nonSequencerTxCounter,
		q.txBytesSizeReceived,
		q.gossipedCounter,
		q.parseFailedCounter,
	)
}

// AddPulledTransaction adds transaction short id to the wanted filter.
func (q *TxInputQueue) AddPulledTransaction(txid base.TransactionID) {
	q.inGate.AddPulled(txid)
}

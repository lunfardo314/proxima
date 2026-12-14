package attacher

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/lunfardo314/proxima/core/core_modules/branches"
	"github.com/lunfardo314/proxima/core/txmetadata"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
	"github.com/lunfardo314/proxima/util/set"
)

type (
	memDAGAccessEnvironment interface {
		WithGlobalWriteLock(fun func())
		GetVertexNoLock(txid base.TransactionID) *vertex.WrappedTx
		AddVertexNoLock(vid *vertex.WrappedTx)
		// RefreshVertex makes the memDAG track a vertex that has just become a full vertex again
		RefreshVertex(vid *vertex.WrappedTx)
		// RememberBadBranch and KnownBadBranchNoLock keep a branch's deterministic rejection
		// after the memDAG has pruned its vertex.
		RememberBadBranch(txid base.TransactionID, err error)
		KnownBadBranchNoLock(txid base.TransactionID) error
		// PolicyRefusedTx returns the error of a transaction ID refused by the blocklist at the
		// input gate, nil otherwise.
		PolicyRefusedTx(txid base.TransactionID) error
		StateStore() global.Store
		GetStemWrappedOutput(branch base.TransactionID) vertex.WrappedOutput
		SendToTippool(vid *vertex.WrappedTx)
		EvidenceBranchSlot(s uint32, healthy bool)
		// RegisterBranchVertices records the vertex set of a branch's past cone for fine-grained pruning.
		RegisterBranchVertices(branchID base.TransactionID, predecessorBranchID base.TransactionID, vertices set.Set[*vertex.WrappedTx])
		TxBytesStore() global.TxBytesStore
		// StoreOracleData keeps a branch's oracle data beside it in the txstore and pushes it to the
		// trusted dagstores (kb/oracle_data.md).
		StoreOracleData(branch base.TransactionID, data []byte)
		// GetTxBytes checks the transaction cache first, then the store.
		GetTxBytes(txid *base.TransactionID) []byte
		// TakeCachedTx returns a pre-parsed transaction from the cache and removes it.
		// Returns nil if not cached.
		TakeCachedTx(txid *base.TransactionID) *transaction.Transaction
		// CachedTxInSolicited sends a pre-parsed transaction to the solicit queue (fast-track, no rate control).
		CachedTxInSolicited(tx *transaction.Transaction)
		// TxBytesFromStoreInSolicited sends raw txstore bytes to the solicit queue (fallback for disk-only lookups).
		TxBytesFromStoreInSolicited(txBytes []byte)
		AddPulledTransaction(txid base.TransactionID)
	}

	pullEnvironment interface {
		PokeMe(me, with *vertex.WrappedTx)
		PokeAllWith(wanted *vertex.WrappedTx)
		PullFromPeers(txid base.TransactionID) int
	}

	postEventEnvironment interface {
		PostEventNewTransaction(vid *vertex.WrappedTx)
		PostEventNewVertex(tx *transaction.Transaction, seqName string)
	}

	Environment interface {
		global.NodeGlobal
		memDAGAccessEnvironment
		pullEnvironment
		postEventEnvironment
		ParseMilestoneData(msVID *vertex.WrappedTx) *seqdata.SequencerData
		EvidencePastConeSize(sz int)
		EvidenceBranchMutations(numMutations int)
		DurationSinceLastMessageFromPeer() time.Duration
		IsConnectedToNetwork() bool
		Branches() *branches.Branches
		EvidenceTxValidationStats(took time.Duration, numIn, numOut int)
		EvidenceBranchInflationBonus(ib uint64)
		// AttachmentDepthCap returns the recursive-pull depth cap (in branches), a
		// constant fixed by configuration. The attacher reads it opaquely and is
		// agnostic about forward sync / LRB / frontier. See sync_semantics.md §2.
		AttachmentDepthCap() int
		// VertexTTLSlots returns the memDAG wall-clock vertex TTL (in slots). A milestone attacher
		// self-aborts once its own vertex has aged past this TTL, so no live attacher outlives its
		// vertex (keeps the size-backstop force-detach assumption intact) and a milestone stuck on a
		// dependency that never resolves during sync stops spinning instead of pinning its past cone.
		VertexTTLSlots() uint32
		// ForwardSyncEnabled reports whether forward sync can service a depth-capped
		// branch. When false (no 'sources'), the attacher shuts the node down at the cap
		// instead of registering an unserviceable sync target.
		ForwardSyncEnabled() bool
	}

	attacher struct {
		Environment
		*ledger.Library // cached library for transaction slot
		pastCone        *vertex.PastCone
		name            string
		err             error
		closed          bool
		pokeMe          func(vid *vertex.WrappedTx)
		// seqTxCost is the attachment cost (numInputs + numProducedOutputs) of the sequencer transaction
		// being attached/built. It is the fixed part of the total cost enforced by checkAttachmentCostBudget
		// (total = directly-reachable past-cone cost + seqTxCost), identical for both attacher types.
		// Milestone attacher: set once to the tip's cost. Incremental attacher: set by InsertInput before
		// each optional input's descent to the builder's cost after applying that input, so the shared
		// early check sees the same total the milestone attacher will compute for the finished tx.
		seqTxCost int
		// costBudget is the effective attachment-cost budget enforced during descent. Defaults to the ledger
		// constant AttachmentCostBudget (the hard, consensus-wide cap the milestone attacher always uses).
		// The incremental attacher may lower it (SetEffectiveCostBudget) to self-throttle below the cap —
		// the sequencer "may assume a budget ≤ maximum". Only the value differs between attacher types; the
		// enforcement logic is identical.
		costBudget int
		// getBaselineStateReader returns a StateReader for a branch.
		// For milestoneAttacher: defaults to GetStateReaderForTheBranch (triggers lazy DB commit).
		// For IncrementalAttacher: set to GetVirtualStateReaderForTheBranch (no DB commit).
		getBaselineStateReader func(base.TransactionID) multistate.StateReader
		// onDetachedVertex is called when the attacher encounters a DetachedVertex during past cone traversal.
		// milestoneAttacher: triggers reattachment via go AttachTransaction(tx, env).
		// IncrementalAttacher: nil — returns error, sequencer abandons the proposal.
		onDetachedVertex func(vid *vertex.WrappedTx, tx *transaction.Transaction)
		// revived holds when this attacher last restarted each abandoned dependency: again only after a
		// full pull deadline, so a dependency whose attacher gives up again at once is not restarted on every
		// pass, while one restarted while the peers were away gets another chance once they are back
		revived map[*vertex.WrappedTx]time.Time
		// providedBaseline is the baseline provided by the caller via AttachTxID(WithBaselineFloor), propagated
		// from a parent attacher. It is NOT the determined baseline (solidifyBaseline still runs and finds
		// the real one, possibly a newer branch). It is a committed-branch FLOOR that bounds baseline
		// solidification: a predecessor already committed in this floor is terminal, so the backward pull
		// stops at the committed frontier instead of fully attaching every not-yet-Good predecessor.
		providedBaseline *base.TransactionID
		// noPull makes the attacher work only with already-materialized vertices: a still-virtual
		// dependency is a fail-fast error instead of a pull/solicit. Set for IncrementalAttacher, which
		// builds a proposal inside the watchdog-protected sequencer loop and must never block on
		// solidification it does not own — an input whose past cone is not solid is simply skipped this
		// tick and stays in the backlog for the async pipeline to solidify.
		noPull bool
		// buildDeadline, when non-zero, bounds the wall-clock time the attacher may spend descending a
		// past cone. Set from the proposal build budget (IncrementalAttacher) so a single build returns
		// within budget even under slow trie/DB I/O. Checked per dependency in refreshDependencyStatus.
		buildDeadline time.Time
	}

	// IncrementalAttacher the sequencer uses it to build a sequencer milestone
	// transaction by adding new tag-along inputs one-by-one. It ensures the past cone is conflict-free
	// It is used to generate the transaction and after that it is discarded.
	// The attacher is agnostic about the exact target timestamp — it only needs the target slot
	// and whether the target is a branch transaction. The exact timestamp is determined later
	// via TimestampLowerBound() when building the final transaction.
	IncrementalAttacher struct {
		attacher
		endorse            []*vertex.WrappedTx
		inputs             []vertex.WrappedOutput
		targetSlot         uint32
		isBranch           bool
		stemOutput         vertex.WrappedOutput
		explicitBaselineID *base.TransactionID
		inflationAmount    uint64
	}

	// milestoneAttacher is used to attach a sequencer transaction
	milestoneAttacher struct {
		attacher
		vid              *vertex.WrappedTx
		providedMetadata *txmetadata.TransactionMetadata
		ctx              context.Context // override global one if not nil
		closeOnce        sync.Once
		pokeChan         chan struct{}
		pokeClosingMutex sync.RWMutex
		finals           attachFinals
		closed           bool
		// startSlot is the slot the attacher started in; its lifetime runs from the later of this and
		// the vertex's SlotWhenAdded, so a restarted attacher gets a full TTL
		startSlot uint32
		// catchUp marks a reattach or revive attacher: its passes take a token of catchUpPasses
		catchUp bool
		// deltaValues of a branch, computed by the consistency check, where a missing transaction
		// body can still be waited for, and checked against the stem in wrap-up
		deltaValues *vertex.DAGDeltaValues
	}

	_attacherOptions struct {
		metadata           *txmetadata.TransactionMetadata
		attachmentCallback func(vid *vertex.WrappedTx, err error)
		calledBy           string
		enforceTimestamp   bool
		ctx                context.Context
		depth              int
		baseline           *base.TransactionID
	}
	AttachTxOption func(*_attacherOptions)

	// final values of attacher run.
	attachFinals struct {
		numInputs   int
		numOutputs  int
		numVertices int
		baseline    base.TransactionID
		// Locally-computed aggregates, always populated by wrapUpAttacher.
		// Used to live on TransactionMetadata as pointers signalling optional
		// presence; here they are always present (metadata-refactor §7).
		CoverageDelta uint64
		// AdjustedCoverageDelta is the delta of the score stored on the vertex, nil when no score was computed
		AdjustedCoverageDelta *uint64
		LedgerCoverage        uint64
		SlotInflation         uint64
		Supply                uint64
		vertex.MutationStats
	}

	SequencerCommandParser interface {
		// ParseSequencerCommandToOutputs analyzes consumed output for sequencer command and produces
		// one or several outputs as an effect of the command. Returns:
		// - nil, nil if a syntactically valid sequencer command is not detected  in the inputs
		// - nil, err if a syntactically valid command can be detected, however it contains errors
		// - list of outputs, nil if it is a success
		ParseSequencerCommandToOutputs(input *ledger.OutputWithID) ([]*ledger.Output, error)
	}
)

var ErrSolidificationDeadline = errors.New("solidification deadline")

// ErrBaselineBelowFloor signals a milestone newer than the retained-history floor whose baseline lies
// below it: the node lacks the baseline state to check it, so the milestone gets no verdict.
var ErrBaselineBelowFloor = errors.New("baseline below the retained-history floor")

// ErrSubstitutedBaselineInPastCone signals a proposal whose past-cone delta holds a milestone attached
// against a substituted floor, not fully checked on this node. Sequencer policy: the sequencer does not
// build on it, as the nodes holding the milestone's own baseline may reject it.
var ErrSubstitutedBaselineInPastCone = errors.New("past cone holds a milestone checked against a substituted baseline")

// ErrAttachmentBudgetExceeded signals that the total attachment cost (directly-reachable past-cone cost +
// seqTxCost) crossed the effective budget during past-cone traversal. Set by the shared checkAttachmentCostBudget
// at the exact step the addition crosses the budget. Milestone attacher: the transaction is invalid (marked Bad).
// Incremental attacher: the just-added optional input does not fit — its delta is rolled back and it is retried later.
var ErrAttachmentBudgetExceeded = errors.New("attachment cost budget exceeded")

// ErrIncrementalInputNotSolid signals that a noPull (incremental proposal) attacher hit a
// still-virtual dependency and refused to pull it. Not a permanent rejection: the input is
// skipped for this build and retried on a later tick once the async pipeline has solidified it.
var ErrIncrementalInputNotSolid = errors.New("incremental attacher: input past cone not solid")

// ErrAttacherTransientStaleState signals that the wrap-up consistency check met a dependency
// reattached during the attacher's run: ReattachVertexNoLock cleared its ledger coverage, which
// comes back when the dependency's own attacher finishes. The consumer is fine and its own past
// cone is unaffected; the milestone attacher waits and checks again, never marks it Bad.
var ErrAttacherTransientStaleState = errors.New("attacher transient stale state")

func WithTransactionMetadata(metadata *txmetadata.TransactionMetadata) AttachTxOption {
	return func(options *_attacherOptions) {
		options.metadata = metadata
	}
}

func WithAttachmentCallback(fun func(vid *vertex.WrappedTx, err error)) AttachTxOption {
	return func(options *_attacherOptions) {
		options.attachmentCallback = fun
	}
}

func WithEnforceTimestampBeforeRealTime(options *_attacherOptions) {
	options.enforceTimestamp = true
}

func WithInvokedBy(name string) AttachTxOption {
	return func(options *_attacherOptions) {
		options.calledBy = name
	}
}

func WithAttachmentDepth(depth int) AttachTxOption {
	return func(options *_attacherOptions) {
		options.depth = depth
	}
}

// WithBaselineFloor records a committed baseline branch on a NEW sequencer-tx dependency as a FLOOR. The
// dependency's attacher still solidifies its own (correct, possibly newer) baseline; the floor only bounds
// the backward pull — a predecessor already committed in the floor is terminal, so the recursion stops at
// the committed frontier instead of fully attaching every not-yet-Good predecessor. Propagated by an
// attacher to its sequencer dependencies, this bounds a recursive catch-up without overriding the
// dependency's real baseline.
func WithBaselineFloor(baselineBranchID base.TransactionID) AttachTxOption {
	return func(options *_attacherOptions) {
		options.baseline = &baselineBranchID
	}
}

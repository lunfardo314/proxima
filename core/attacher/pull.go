package attacher

import (
	"fmt"
	"sync/atomic"
	"time"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/util"
)

// recordCapBranch handles the branch the attacher just stopped at (it would not pull it because of
// the depth cap). With forward sync enabled it is registered as a forward-sync target (deterministic
// per lineage, so AddSyncTarget is idempotent; log only the first insert) and the attacher waits.
// With forward sync disabled (no 'sources') there is nothing to service the target: recursion alone
// could not reach committed state within the cap. The attacher is aborted with errDepthCapNoSync,
// which is logged and dropped without marking the milestone Bad. It is not a node halt: the chain
// of branches that led here is whatever a peer chose to send, and a fabricated far-ahead chain must
// not be able to stop a node. If the network really is that far ahead, every milestone fails the
// same way and the log says what to do: configure 'sources' or restore a fresher snapshot.
// Returns false when the attacher cannot continue.
func (a *attacher) recordCapBranch(branchID base.TransactionID) bool {
	if !a.ForwardSyncEnabled() {
		a.setError(fmt.Errorf("%w: depth cap %d hit at branch %s (slot %d). Configure 'sources' or restore from a fresher snapshot",
			errDepthCapNoSync, a.AttachmentDepthCap(), branchID.StringShort(), branchID.Slot()))
		return false
	}
	if global.AddSyncTarget(branchID) {
		a.Log().Infof("[forward_sync] target added: %s (slot %d), attacher at depth cap %d",
			branchID.StringShort(), branchID.Slot(), a.AttachmentDepthCap())
	}
	return true
}

func (a *attacher) pullIfNeeded(deptVID *vertex.WrappedTx) bool {
	ok := true
	// pullFromPeers is only may be needed for the virtual tx
	// all information about pullFromPeers is contained in the vertex. It is equally available to all attachers that need the vertex
	deptVID.UnwrapVirtualTx(func(virtualTx *vertex.VirtualTransaction) {
		ok = a.pullIfNeededUnwrapped(virtualTx, deptVID)
	})
	return ok
}

func (a *attacher) pullIfNeededUnwrapped(virtualTx *vertex.VirtualTransaction, deptVID *vertex.WrappedTx) bool {
	// Reached only for a still-virtual dependency. A noPull attacher (the incremental proposal
	// builder) must not block on solidification inside the watchdog-protected sequencer loop, but it
	// still has to get the dependency solidified — otherwise a tag-along whose predecessor this node
	// never attached (e.g. it tags along a different sequencer, so it was dropped as unsolicited)
	// stays virtual forever and the input can never be consumed. So: fire an async, non-blocking
	// solicit for a non-branch dependency (local cache / txstore / peer pull), then report not-solid
	// and skip the input this tick. A later proposer loop finds it solid and consumes it. The work
	// stays bounded — one solicit per input, no synchronous recursion — and is further bounded by the
	// attachment-cost budget and buildDeadline. Branch dependencies are never pulled here: a branch in
	// a proposal's past cone is the baseline and must already be in the state.
	if a.noPull {
		if a.pastCone.IsInTheState(deptVID) {
			return true
		}
		if !deptVID.IsBranchTransaction() {
			a.solicitVirtualDependency(virtualTx, deptVID)
		}
		a.setError(fmt.Errorf("%w: %s", ErrIncrementalInputNotSolid, deptVID.IDShortString()))
		return false
	}

	repeatPullAfter, maxPullAttempts := a.TxPullParameters()

	// The depth cap is a PURE CONSTANT given the configuration (AttachmentDepthCap()).
	// The attacher is agnostic about forward sync, the LRB, and any frontier: the only
	// thing that bounds the backward pull is the depth, and the only base case that
	// terminates the recursion is "dependency already in committed state" (handled
	// below via pastCone.IsInTheState). Coupling this to a forward-sync frontier was
	// the 2026-06-20 freeze. See sync_semantics.md §2.
	// Cap only on BRANCH dependencies. Depth counts branches, so the branch the backward walk
	// stops at is exactly the one forward sync must commit (the target). Non-branch deps are
	// always pulled — capping on one would leave forward sync with no committable target.
	depth := deptVID.GetAttachmentDepthNoLock()
	depID := deptVID.ID()
	depIsBranch := depID.IsBranchTransaction()
	isDepthCapped := func() bool {
		return depIsBranch && depth > a.AttachmentDepthCap()
	}

	if virtualTx.PullRulesDefined() {
		if virtualTx.PullPatienceExpired(maxPullAttempts, isDepthCapped) {
			// solidification deadline
			a.Log().Errorf("SOLIDIFICATION FAILURE %s at depth %d, hex: %s attacher: %s ",
				deptVID.IDShortString(), depth, util.Ref(deptVID.ID()).StringHex(), a.Name())
			a.setError(fmt.Errorf("%w(%d x %v): can't solidify %s",
				ErrSolidificationDeadline, maxPullAttempts, repeatPullAfter, deptVID.IDShortString()))
			// The patience bounds this attacher, not the dependency: an attacher that needs it later,
			// once the peers are back, pulls it again instead of giving up without a single pull.
			virtualTx.SetPullNeeded()
			return false
		}
		if virtualTx.PullNeeded(isDepthCapped) {
			a.pullFromPeers(virtualTx, deptVID, repeatPullAfter)
		} else if isDepthCapped() {
			// pull-rules already defined but capped: not pulling, waiting for forward sync
			return a.recordCapBranch(depID)
		}
		return true
	}

	if a.pastCone.IsInTheState(deptVID) {
		return true
	}

	// not in the state or not known 'inTheState status'

	// Depth cap (branches only): beyond AttachmentDepthCap() branches back, stop descending —
	// even when the branch is available locally in the cache/txstore. Otherwise a single
	// far-ahead milestone makes the recursive walk materialize the whole branch chain back to
	// genesis via the txstore, an unbounded past cone / memDAG (the 2026-06-14 lagging-node
	// wedge: depth 900, memDAG that never heals). The cap is sized by configuration (large when
	// forward sync is off, so recursion alone bridges a realistic gap; small when it is on). At
	// the cap the attacher does not pull the branch but adds it as a forward-sync target and
	// polls until it is committed. SetPullNeeded marks it so the PullRulesDefined branch governs
	// subsequent visits; while capped, PullNeeded/PullPatienceExpired stay false, so it waits
	// without spinning and without a premature solidification deadline.
	if isDepthCapped() {
		virtualTx.SetPullNeeded()
		return a.recordCapBranch(depID)
	}

	if depID.IsSequencerTransaction() && depID.Slot()+oldSolicitLogSlots < ledger.TimeNow().Slot {
		a.evidenceOldSolicit(depID, depth)
	}

	// try the transaction cache first (pre-parsed, no re-parsing needed),
	// then fall back to the txstore. Local lookups are cheap and not a DoS vector,
	// unlike peer pulls which are depth-capped.
	if a.solicitLocally(virtualTx, depID, repeatPullAfter) {
		return true
	}
	virtualTx.SetPullNeeded()
	a.pullFromPeers(virtualTx, deptVID, repeatPullAfter)
	return true
}

// oldSolicitsLogged bounds the log lines about milestones older than the memDAG TTL being solicited:
// the counter in the memstats line says how many, the first lines say which attachers ask for them.
// A restarted node has been seen attaching thousands of confirmed milestones up to 128 slots old,
// which no live transaction references.
// Lines start at oldSolicitLogSlots, below the memDAG TTL counted by old_solicit: the walk is
// started by a dependency younger than the TTL, which must be logged too. Live deltas are 0-4 slots deep.
var oldSolicitsLogged atomic.Int32

const (
	maxOldSolicitsLogged = 200
	oldSolicitLogSlots   = 8
)

func (a *attacher) evidenceOldSolicit(depID base.TransactionID, depth int) {
	if depID.Slot()+a.VertexTTLSlots() < ledger.TimeNow().Slot {
		a.IncCounter("old_solicit")
	}
	if oldSolicitsLogged.Add(1) > maxOldSolicitsLogged {
		return
	}
	phase := "past cone"
	if a.pastCone.GetBaseline() == nil {
		phase = "baseline"
	}
	a.Log().Warnf("[old solicit] attacher %s solicits %s, %d slots old, at depth %d during %s solidification",
		a.name, depID.StringShort(), ledger.TimeNow().Slot-depID.Slot(), depth, phase)
}

// solicitLocally queues the dependency from the transaction cache or the txstore, if found there.
// It records the solicit as a pull, so every attacher waiting on the dependency waits for the pull
// period instead of queueing another copy on each pass: thousands of attachers stuck in a reattach
// burst otherwise flood the solicit queue with copies of the same transactions until memory runs out.
func (a *attacher) solicitLocally(virtualTx *vertex.VirtualTransaction, depID base.TransactionID, repeatPullAfter time.Duration) bool {
	if tx := a.TakeCachedTx(util.Ref(depID)); tx != nil {
		a.CachedTxInSolicited(tx)
	} else if txBytes := a.GetTxBytes(util.Ref(depID)); len(txBytes) > 0 {
		a.TxBytesFromStoreInSolicited(txBytes)
	} else {
		return false
	}
	virtualTx.SetPullNeeded()
	virtualTx.SetPullHappened(repeatPullAfter)
	return true
}

// solicitVirtualDependency kicks off asynchronous solidification of a still-virtual dependency without
// blocking: it materializes from the local transaction cache or txstore if present, otherwise requests it
// from peers. Fire-and-forget — the caller reports the dependency as not-yet-solid and retries on a later
// loop. Used by the noPull (incremental proposal) attacher so tag-along predecessors this node has not
// attached still get pulled in.
func (a *attacher) solicitVirtualDependency(virtualTx *vertex.VirtualTransaction, deptVID *vertex.WrappedTx) {
	// solicited already and not due again: the proposer loop calls this on every tick
	if virtualTx.PullRulesDefined() && !virtualTx.PullNeeded(func() bool { return false }) {
		return
	}
	repeatPullAfter, _ := a.TxPullParameters()
	if a.solicitLocally(virtualTx, deptVID.ID(), repeatPullAfter) {
		return
	}
	virtualTx.SetPullNeeded()
	a.pullFromPeers(virtualTx, deptVID, repeatPullAfter)
}

func (a *attacher) pullFromPeers(virtualTx *vertex.VirtualTransaction, deptVID *vertex.WrappedTx, repeatPullAfter time.Duration) {
	// notify poker to poke add this attacher to notification list of the dependency
	if a.pokeMe != nil {
		a.pokeMe(deptVID)
	}
	// add transaction to the wanted/expected list in the input queue
	a.AddPulledTransaction(deptVID.ID())
	// do not pullFromPeers is node is not connected to any peer longer than 2 pullFromPeers repeat periods
	if a.DurationSinceLastMessageFromPeer() <= 2*repeatPullAfter {
		a.PullFromPeers(deptVID.ID())
		virtualTx.SetPullHappened(repeatPullAfter)
	}
}

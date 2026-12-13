package factory

import (
	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
)

// ScoreActivationSlot is the first slot from which a v3 sequencer ranks candidates by the adjusted
// coverage (kb/dag_semantics.md, adjusted coverage; kb/coverage_adjustment.md): 1000 slots after
// library upgrade 4, 2026-11-03 15:04:19 UTC. It belongs to the node release, not to the
// configuration: sequencers ranking by different measures in one slot choose different lineages for
// the same inputs, so every node switches at the same slot. A variable only so that tests and
// rehearsals can set it. A ledger whose genesis carries upgrade 4 ranks by score from its start
// (ScoreActive).
var ScoreActivationSlot uint32 = ledger.Upgrade4Slot + 1000

// ScoreActive tells whether a slot is ranked by the adjusted coverage on this ledger.
func ScoreActive(slot uint32) bool {
	return slot >= ScoreActivationSlot || ledger.L(slot).FoldedUpgrades() >= 4
}

// Ranking is implemented by the sequencer: whether the comparisons of a target slot rank by the
// adjusted coverage, and whether the branch policy passes over a branch of the target slot
// (branch_policy.go).
type Ranking interface {
	RankByScore(slot uint32) bool
	PassedOver(br *vertex.WrappedTx) bool
}

// RankValue is what a v3 sequencer ranks a candidate by: the adjusted coverage in a slot ranked by
// score, the classical coverage otherwise. A milestone's eligibility is decided by it too, against
// the own latest milestone of the slot (task.Run). In a slot ranked by score, a candidate the node
// cannot score ranks lowest: its baseline was not attached against its own history.
func RankValue(env Ranking, a *attacher.IncrementalAttacher, ts base.LedgerTime) uint64 {
	if !env.RankByScore(ts.Slot) {
		return a.RankLedgerCoverage(ts)
	}
	score, ok := a.RankScore(ts)
	if !ok {
		return 0
	}
	return score
}

// BranchPreferred tells whether branch b1 ranks above branch b2 of the same slot: a branch the branch
// policy passes over below every other, then the larger score in a slot ranked by score, the larger
// coverage otherwise, and between tied branches the lottery of library upgrade 9 (upgrade 7's
// tie-break before it). It orders the slot's branches for the first move; candidates are compared
// by it only where ByBranchOrder says so.
func BranchPreferred(env Ranking, b1, b2 *vertex.WrappedTx) bool {
	if p1, p2 := env.PassedOver(b1), env.PassedOver(b2); p1 != p2 {
		return p2
	}
	if env.RankByScore(b1.Slot()) {
		return vertex.IsPreferredMilestoneByScore(b1, b2)
	}
	return vertex.IsPreferredMilestoneAgainstTheOther(b1, b2)
}

// SlotBranchOf is the baseline of a milestone when it is a branch of the slot, in a slot with library
// upgrade 9 and in the memDAG, nil otherwise: the branch whose order decides between candidates
// (RanksAtLeast).
func SlotBranchOf(env attacher.Environment, vid *vertex.WrappedTx, slot uint32) *vertex.WrappedTx {
	id, ok := vid.BaselineBranch()
	if !ok || id.Slot() != slot || !ledger.L(slot).HasUpgrade9() {
		return nil
	}
	if vid.IsBranchTransaction() {
		return vid
	}
	return LookupVertex(env, id)
}

// SlotBranch is SlotBranchOf for the baseline of an attacher.
func SlotBranch(env attacher.Environment, a *attacher.IncrementalAttacher, slot uint32) *vertex.WrappedTx {
	id := a.BaselineBranch()
	if id == nil || id.Slot() != slot || !ledger.L(slot).HasUpgrade9() {
		return nil
	}
	return LookupVertex(env, *id)
}

// LookupVertex returns the vertex of txid in the memDAG, nil if there is none. Unlike AttachTxID it
// never adds one: ranking must not bring back a branch the memDAG has pruned and keep it there.
func LookupVertex(env attacher.Environment, txid base.TransactionID) (vid *vertex.WrappedTx) {
	env.WithGlobalWriteLock(func() {
		vid = env.GetVertexNoLock(txid)
	})
	return
}

// ByBranchOrder tells whether candidates on branches b1 and b2 of the slot (SlotBranch, nil for none)
// rank by the order of the branches: two different branches, neither passed over by the branch
// policy. A candidate on a branch passed over ranks by value against the others, as every candidate
// did before library upgrade 9: the sequencer stays off that branch while the lineages it prefers
// outweigh it, and follows the others onto it when they build there. The policy is local, decided
// on arrival times other nodes may judge differently or not at all, so ranking the branch last
// outright would leave the sequencer's chain out of the branch the network builds.
func ByBranchOrder(env Ranking, b1, b2 *vertex.WrappedTx) bool {
	return b1 != nil && b2 != nil && b1 != b2 && !env.PassedOver(b1) && !env.PassedOver(b2)
}

// RanksAtLeast tells whether a candidate of value v1 ranks at least as high as one of value v2. Two
// candidates on different branches of the slot, b1 and b2 (SlotBranch), rank by the order of the
// branches (ByBranchOrder), so the sequencer builds on the branch the slot prefers unless one on
// another branch ranks above it by score: ranking by value would join the largest chains first, and
// the lottery would decide only among equals in capital (kb/library_upgrade9.md). Any other two rank
// by value; nil stands for no branch of the slot.
func RanksAtLeast(env Ranking, v1 uint64, b1 *vertex.WrappedTx, v2 uint64, b2 *vertex.WrappedTx) bool {
	if ByBranchOrder(env, b1, b2) {
		switch {
		case BranchPreferred(env, b1, b2):
			return true
		case BranchPreferred(env, b2, b1):
			return false
		}
	}
	return v1 >= v2
}

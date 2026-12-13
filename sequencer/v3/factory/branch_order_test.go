package factory

import (
	"testing"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// scoreEnv stands in for the sequencer: every slot is ranked by score.
type scoreEnv struct{ environment }

func (scoreEnv) RankByScore(uint32) bool { return true }

func (scoreEnv) Tracef(string, string, ...any) {}

// branchWithScore wraps a random branch transaction ID of the slot as a vertex with the given score.
func branchWithScore(slot uint32, score uint64) *vertex.WrappedTx {
	vid := vertex.WrapTxID(base.RandomTransactionID(true, 1, base.T(slot, 0)))
	vid.SetScore(score)
	return vid
}

// TestFirstMoveBranchOrder replays the first move of upgrade 9's rehearsal finding: pairing by value
// joins the two largest chains on one branch before the lottery is consulted. A first move on the
// branch the slot prefers is posted even when a pair on another branch was posted with a larger
// value, and once it is, no pair on a less preferred branch is posted, however large its value. On one
// branch, and for skeletons with no branch of the slot (the improvement rounds), the value decides.
// Ties on score, decided by the lottery, are covered by the tests of package vertex.
func TestFirstMoveBranchOrder(t *testing.T) {
	preferred, other := branchWithScore(10, 2000), branchWithScore(10, 1000)
	f := &Factory{environment: scoreEnv{}, targetSlot: 10}

	require.True(t, BranchPreferred(f, preferred, other))
	require.False(t, BranchPreferred(f, other, preferred))

	// the pair of the two largest chains on the other branch comes first
	require.True(t, f.raiseBestValue(10, 350, other))
	// the pair on the preferred branch is posted although its value is smaller, and lowers the best
	require.True(t, f.raiseBestValue(10, 310, preferred))
	require.EqualValues(t, 310, f.BestValue())
	// the other branch does not come back, whatever its value
	require.False(t, f.raiseBestValue(10, 900, other))
	// on the preferred branch the value decides
	require.False(t, f.raiseBestValue(10, 300, preferred))
	require.True(t, f.raiseBestValue(10, 320, preferred))
	// a skeleton with no branch of the slot ranks by value
	require.False(t, f.raiseBestValue(10, 319, nil))
	require.True(t, f.raiseBestValue(10, 400, nil))

	// the proposer's drain applies the same order
	require.True(t, RanksAtLeast(f, 310, preferred, 350, other))
	require.False(t, RanksAtLeast(f, 350, other, 310, preferred))
	require.True(t, RanksAtLeast(f, 350, other, 310, nil))
}

// TestFirstMoveReady checks what releases the hold on the slot's first move. Without an order of the
// slot's branches (before library upgrade 9) any skeleton endorsing another sequencer's milestone
// does. From upgrade 9 only the best skeleton on the preferred branch does: the first move would
// otherwise go out on a branch the slot does not prefer, and the moves after it rank by value.
func TestFirstMoveReady(t *testing.T) {
	preferred, other := branchWithScore(10, 2000), branchWithScore(10, 1000)

	t.Run("no order of the branches: an endorsing skeleton", func(t *testing.T) {
		f := &Factory{environment: scoreEnv{}, targetSlot: 10}
		require.True(t, f.raiseBestValue(10, 100, nil))
		f.posted(10, false)
		require.False(t, f.FirstMoveReady())
		f.posted(10, true)
		require.True(t, f.FirstMoveReady())
	})
	t.Run("another branch preferred: only a skeleton on it", func(t *testing.T) {
		f := &Factory{environment: scoreEnv{}, targetSlot: 10}
		f.setPreferredBranch(10, preferred, 2, true)
		// an endorsing pair on the other branch, first to be solid, does not release the hold
		require.True(t, f.raiseBestValue(10, 350, other))
		f.posted(10, true)
		require.False(t, f.FirstMoveReady())
		require.True(t, f.raiseBestValue(10, 310, preferred))
		f.posted(10, true)
		require.True(t, f.FirstMoveReady())
	})
	t.Run("a branch of the slot not scored yet: no release, it may be the preferred one", func(t *testing.T) {
		f := &Factory{environment: scoreEnv{}, targetSlot: 10}
		f.setPreferredBranch(10, preferred, 2, false)
		require.True(t, f.raiseBestValue(10, 310, preferred))
		f.posted(10, true)
		require.False(t, f.FirstMoveReady())
		f.setPreferredBranch(10, preferred, 2, true)
		require.True(t, f.FirstMoveReady())
	})
	t.Run("own branch preferred: the own branch alone, once another branch is known", func(t *testing.T) {
		f := &Factory{environment: scoreEnv{}, targetSlot: 10}
		f.setPreferredBranch(10, preferred, 1, true)
		require.True(t, f.raiseBestValue(10, 200, preferred))
		f.posted(10, false)
		require.False(t, f.FirstMoveReady(), "alone in the slot so far: wait for the others' branches")
		f.setPreferredBranch(10, preferred, 2, true)
		require.True(t, f.FirstMoveReady())
	})
}

// TestPassedOverBranchByValue covers the branch policy after the first move. From library upgrade 9
// every move ranks by the order of the slot's branches before value, so a branch the policy passes over
// at the first move but ranked first by score, as a branch lifted by milestones held back and published
// late can be, would be taken at the next move. A branch passed over is ordered last among the slot's
// branches, and a candidate on it ranks by value against the others: it is not taken while the line
// the first move took weighs more, and it is taken once it weighs more, as when the other sequencers
// build on it. The decision lasts for the target slot only.
func TestPassedOverBranchByValue(t *testing.T) {
	heldBack, honest, third := branchWithScore(10, 3000), branchWithScore(10, 2000), branchWithScore(10, 1000)
	f := &Factory{environment: scoreEnv{}, targetSlot: 10}
	require.True(t, BranchPreferred(f, heldBack, honest), "by score the held-back branch leads")

	f.passedOver = map[base.TransactionID]struct{}{heldBack.ID(): {}}
	require.True(t, f.PassedOver(heldBack))
	require.True(t, BranchPreferred(f, honest, heldBack), "the slot's order puts it last")
	require.False(t, BranchPreferred(f, heldBack, honest))
	require.True(t, BranchPreferred(f, honest, third), "among the others the score decides")
	require.False(t, ByBranchOrder(f, heldBack, honest))
	require.True(t, ByBranchOrder(f, honest, third))

	// the first move took the honest branch; a re-anchor onto the held-back branch weighing less is not
	// posted, one weighing more is
	require.True(t, f.raiseBestValue(10, 310, honest))
	require.False(t, f.raiseBestValue(10, 300, heldBack))
	require.True(t, RanksAtLeast(f, 310, honest, 300, heldBack))
	require.True(t, f.raiseBestValue(10, 900, heldBack))
	require.False(t, RanksAtLeast(f, 310, honest, 900, heldBack))
	// between branches neither passed over, the order still decides
	require.False(t, RanksAtLeast(f, 900, third, 310, honest))

	f.SetTargetSlot(11)
	require.False(t, f.PassedOver(heldBack))
}

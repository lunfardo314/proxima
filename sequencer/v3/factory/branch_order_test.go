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

// TestPassOverVerdictConvergesAfterFirstMove reproduces a split of the slot between two groups of
// sequencers that judged one milestone differently. The late-arrival policy is local: a milestone near
// the lateness bound makes group A pass over the preferred branch P, while group B does not. Group A's
// first move takes the other branch Q, where it joins the larger value; group B's takes P. Both must
// meet on P at their next move: only the order of the slot's branches decides there, the same on every
// node. A verdict that also ranked P by value after the first move kept group A on Q and group B on P
// for the whole slot, and with the capital split neither could issue a healthy branch.
func TestPassOverVerdictConvergesAfterFirstMove(t *testing.T) {
	preferred, other := branchWithScore(10, 3000), branchWithScore(10, 2000)
	groupA := &Factory{environment: scoreEnv{}, targetSlot: 10}
	groupB := &Factory{environment: scoreEnv{}, targetSlot: 10}

	// only group A passes over the preferred branch; its first move leaves the branch out
	groupA.passedOver = map[base.TransactionID]struct{}{preferred.ID(): {}}
	require.True(t, groupA.PassedOver(preferred))
	require.False(t, groupB.PassedOver(preferred))

	// first moves: A on the other branch with the larger value, B on the preferred one
	require.True(t, groupA.raiseBestValue(10, 900, other))
	require.True(t, groupB.raiseBestValue(10, 300, preferred))

	// later moves: both groups rank the branches alike, the verdict does not enter the order
	for _, f := range []*Factory{groupA, groupB} {
		require.True(t, BranchPreferred(f, preferred, other))
		require.True(t, RanksAtLeast(f, 300, preferred, 900, other))
		require.False(t, RanksAtLeast(f, 900, other, 300, preferred))
	}
	// group A moves onto the preferred branch although its line on the other weighs more; group B stays
	require.True(t, groupA.raiseBestValue(10, 300, preferred), "group A joins the preferred branch")
	require.False(t, groupB.raiseBestValue(10, 900, other), "group B stays on the preferred branch")

	// the verdict lasts for the target slot only
	groupA.SetTargetSlot(11)
	require.False(t, groupA.PassedOver(preferred))
}

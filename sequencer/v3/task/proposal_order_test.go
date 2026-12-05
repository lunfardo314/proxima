package task

import (
	"testing"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// rankByScore stands in for the sequencer: every slot is ranked by score.
type rankByScore struct{}

func (rankByScore) RankByScore(uint32) bool { return true }

// TestBetterProposalBranchOrder checks that between proposals on different branches of the slot the
// preferred branch wins however much heavier the other is: a proposal joining the largest chains on a
// branch the slot does not prefer must not win over one on the lottery's branch. On one branch, or with
// no branch of the slot, the rank value decides as before.
func TestBetterProposalBranchOrder(t *testing.T) {
	branch := func(score uint64) *vertex.WrappedTx {
		vid := vertex.WrapTxID(base.RandomTransactionID(true, 1, base.T(10, 0)))
		vid.SetScore(score)
		return vid
	}
	preferred, other := branch(2000), branch(1000)
	env := rankByScore{}

	onPreferred := &finalProposal{rankValue: 310, branch: preferred}
	heavierElsewhere := &finalProposal{rankValue: 350, branch: other}
	require.Same(t, onPreferred, betterProposal(env, onPreferred, heavierElsewhere))
	require.Same(t, onPreferred, betterProposal(env, heavierElsewhere, onPreferred))

	heavierOnPreferred := &finalProposal{rankValue: 320, branch: preferred}
	require.Same(t, heavierOnPreferred, betterProposal(env, onPreferred, heavierOnPreferred))

	noBranch := &finalProposal{rankValue: 400}
	require.Same(t, noBranch, betterProposal(env, onPreferred, noBranch))
}

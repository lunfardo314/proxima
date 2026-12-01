package ledger

import (
	"testing"

	"github.com/lunfardo314/proxima/ledger/txbuildercore"

	"github.com/stretchr/testify/require"
)

// The test vectors of Annex A of kb/library_upgrade9.md, produced by an independent reference
// implementation with exact integer arithmetic: every node must compute these bits.

func TestLotteryDrawVectors(t *testing.T) {
	for _, c := range []struct{ u, e uint64 }{
		{0x0000000000000000, 274877906944},
		{0x0000000000000001, 270582939648},
		{0x0000000000000002, 268070544839},
		{0x0000000000000003, 266287972352},
		{0x00000000FFFFFFFF, 137438953472},
		{0x0000000100000000, 137438953471},
		{0x5555555555555555, 6807362106},
		{0x7FFFFFFFFFFFFFFF, 4294967296},
		{0x8000000000000000, 4294967296},
		{0xAB54A98CEB1F0AD2, 2488332353},
		{0xBFFFFFFFFFFFFFFF, 1782572487},
		{0xFFFFFFFF00000000, 2},
		{0xFFFFFFFFFFFFFFFE, 1},
		{0xFFFFFFFFFFFFFFFF, 0},
	} {
		require.EqualValues(t, c.e, LotteryDraw(c.u), "U = %#016x", c.u)
	}
}

func TestLotteryTermVectors(t *testing.T) {
	const sigma = 10_000_000
	c1 := txbuildercore.LotteryC1(99_484_886_000_000)
	for _, c := range []struct{ g, u, e, t uint64 }{
		{904408054545, 0x5555555555555555, 6807362106, 3868528},
		{904408054545, 0x7FFFFFFFFFFFFFFF, 4294967296, 5000000},
		{1808816109090, 0x5555555555555555, 6807362106, 5578858},
		{452204027272, 0xAB54A98CEB1F0AD2, 2488332353, 4632374},
		{0, 0x0000000000000000, 274877906944, 0},
	} {
		require.EqualValues(t, c.e, LotteryDraw(c.u))
		require.EqualValues(t, c.t, LotteryTerm(sigma, c.g, c.e, c1), "g = %d, U = %#016x", c.g, c.u)
	}
}

// Ties: equal T falls to the smaller E/g, then the smaller E; weight-0 branches all have T = 0 and
// are ordered by the smaller E alone.
func TestLotteryRankTies(t *testing.T) {
	require.Equal(t, 1, LotteryRank{T: 5, E: 100, G: 10}.Compare(LotteryRank{T: 4, E: 1, G: 10}))
	require.Equal(t, 1, LotteryRank{T: 5, E: 100, G: 20}.Compare(LotteryRank{T: 5, E: 100, G: 10}), "smaller E/g first")
	require.Equal(t, 1, LotteryRank{T: 0, E: 3, G: 0}.Compare(LotteryRank{T: 0, E: 7, G: 0}), "weight 0: smaller E first")
	require.Equal(t, 0, LotteryRank{T: 0, E: 3, G: 0}.Compare(LotteryRank{T: 0, E: 3, G: 0}))
}

package txbuildercore

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The curve's test vectors of Annex A of kb/library_upgrade9.md, produced by an independent
// reference implementation with exact integer arithmetic.
func TestLotteryCurveVectors(t *testing.T) {
	c1 := LotteryC1(99_484_886_000_000)
	require.EqualValues(t, 904408054545, c1)
	for _, c := range []struct{ x, g uint64 }{
		{0, 0},
		{1000000, 500000},
		{452204027272, 339153020453},
		{904408054545, 904408054545},
		{904408054546, 904408054546},
		{1808816109090, 1808816109090},
		{1808816109091, 1808816109090},
		{3617632218180, 2713224163635},
		{1000000000000000, 500904408054545},
	} {
		require.EqualValues(t, c.g, LotteryCurve(c.x, c1), "x = %d", c.x)
	}
}

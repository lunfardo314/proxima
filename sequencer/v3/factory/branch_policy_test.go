package factory

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestLateBound checks the too-late bound of the late-arrival policy: lateMinTicks for a chain with
// no capital, linear in the chain's capital as a share of the supply, lateMaxTicks from
// 1/lateFullCapitalShare of the supply on, and lateMaxTicks when the supply is unknown.
func TestLateBound(t *testing.T) {
	const supply = 100_000_000
	full := uint64(supply / lateFullCapitalShare)

	require.EqualValues(t, lateMinTicks, lateBound(0, supply))
	require.InDelta(t, float64(lateMinTicks+lateMaxTicks)/2, lateBound(full/2, supply), 1e-9)
	require.EqualValues(t, lateMaxTicks, lateBound(full, supply))
	require.EqualValues(t, lateMaxTicks, lateBound(supply, supply))
	require.EqualValues(t, lateMaxTicks, lateBound(1, 0))

	// monotonic in the capital
	prev := lateBound(0, supply)
	for c := uint64(0); c <= full; c += full / 100 {
		b := lateBound(c, supply)
		require.GreaterOrEqual(t, b, prev)
		prev = b
	}
}

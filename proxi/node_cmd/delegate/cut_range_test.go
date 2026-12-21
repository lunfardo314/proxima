package delegate

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The sequencer's cut is free data: above 1000 promille it leaves a delegator nothing, and must
// not wrap into a share of 65535 with an advance to match.
func TestMaxDelegatorCutRange(t *testing.T) {
	require.EqualValues(t, 1000, maxDelegatorCut(0))
	require.EqualValues(t, 900, maxDelegatorCut(100))
	require.EqualValues(t, 0, maxDelegatorCut(1000))
	require.EqualValues(t, 0, maxDelegatorCut(1001))
	require.EqualValues(t, 0, maxDelegatorCut(65535))

	require.EqualValues(t, 900_000, calcAdvanceEstimate(1_000_000, 100, false, 900))
	require.EqualValues(t, 0, calcAdvanceEstimate(1_000_000, 1001, false, 900))
}

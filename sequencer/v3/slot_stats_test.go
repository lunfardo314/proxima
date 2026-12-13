package v3

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFinalZoneKind checks that SLOT STATS names the final consolidation's tries in one entry: the
// count and the first and last tick, instead of one counter per tick.
func TestFinalZoneKind(t *testing.T) {
	require.Equal(t, "final", finalZoneKind(nil))
	require.Equal(t, "final (1 tries, ticks 114-114)", finalZoneKind([]uint8{114}))
	require.Equal(t, "final (12 tries, ticks 114-125)", finalZoneKind([]uint8{114, 115, 116, 117, 118, 119, 120, 121, 122, 123, 124, 125}))
}

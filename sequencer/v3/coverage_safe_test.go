package v3

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestCoverageSafeAt checks the no-branch mode's decision to stop seeking coverage. It holds only
// while the own latest milestone is on the preferred branch of the slot. The case seen live: the
// first move on the own branch was healthy and held by a peer, the own branch then lost, and the
// latched decision kept the chain on the losing branch for the rest of the slot.
func TestCoverageSafeAt(t *testing.T) {
	tests := []struct {
		name                 string
		safe                 bool
		onPreferredBranch    bool
		healthyAndReferenced bool
		want                 bool
	}{
		{"not safe yet, own milestone not healthy or not held", false, true, false, false},
		{"becomes safe: healthy, held, on the preferred branch", false, true, true, true},
		{"stays safe on the preferred branch", true, true, false, true},
		// the stranding: the own branch lost, so coverage seeking resumes
		{"safe, own branch lost", true, false, true, false},
		// a milestone held by peers of the losing branch must not make it safe again
		{"not safe, healthy and held, off the preferred branch", false, false, true, false},
		{"not safe, off the preferred branch", false, false, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, coverageSafeAt(tt.safe, tt.onPreferredBranch, func() bool { return tt.healthyAndReferenced }))
		})
	}
}

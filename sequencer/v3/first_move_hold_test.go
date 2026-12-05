package v3

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// TestFirstMoveHeld checks the decision behind holdFirstMove: the slot's first move waits only while
// the own branch is the latest own milestone and the pair to build from is not ready
// (factory.FirstMoveReady, tested in its package), and only until the grace past the post-branch
// consolidation tick ends.
func TestFirstMoveHeld(t *testing.T) {
	const pbc = 9
	tests := []struct {
		name          string
		tick          uint8
		ownBranchOnly bool
		ready         bool
		held          bool
	}{
		// the race seen live: own branch attached, no pair on another branch posted yet
		{"own branch alone at the post-branch tick", pbc, true, false, true},
		{"own branch alone, last tick of the grace", pbc + firstMoveGraceTicks - 1, true, false, true},
		// grace over: a sequencer alone or far ahead must still make its first move
		{"own branch alone, grace over", pbc + firstMoveGraceTicks, true, false, false},
		{"own branch alone, well past the grace", 60, true, false, false},
		// the pair to build from is posted: no waiting
		{"pair ready", pbc, true, true, false},
		// the own latest milestone is not the own branch of the slot (no own branch, or the first
		// move already made): the gate does not apply
		{"no own branch of the slot", pbc, false, false, false},
		{"no own branch, pair ready", pbc, false, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.held, firstMoveHeld(tt.tick, pbc, tt.ownBranchOnly, tt.ready))
		})
	}
}

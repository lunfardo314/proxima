package txbuildercore

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// A decommissioning sequencer is no delegation target (kb/seq_decommission.md): the one
// filter every random delegation draw goes through leaves it out, whatever else it offers.
func TestDelegationCandidatesDropDecommissioning(t *testing.T) {
	ok := SequencerCandidate{ShareLeft: 900, Balance: 10}
	ok.ID[0] = 1
	leaving := ok
	leaving.ID[0] = 2
	leaving.Decommissioning = true
	got := DelegationCandidates([]SequencerCandidate{ok, leaving}, 0, 0)
	require.Len(t, got, 1)
	require.Equal(t, ok.ID, got[0].ID)
}

// Down is inactive for more than one delegation epoch: the output in the LRB state more than
// epochSlots older than the LRB.
func TestSequencerDown(t *testing.T) {
	c := SequencerCandidate{Slot: 1000}
	require.False(t, c.Down(1600, 600), "exactly one epoch old is not down yet")
	require.True(t, c.Down(1601, 600))
	require.False(t, c.Down(1006, 600), "inactive but not down")
}

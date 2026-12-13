package factory

import (
	"testing"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// ownAt makes an own sequencer output at the slot and tick; tick 0 makes it a branch.
func ownAt(slot uint32, tick uint8) vertex.WrappedOutput {
	return vertex.WrappedOutput{VID: vertex.WrapTxID(base.RandomTransactionID(true, 1, base.T(slot, tick)))}
}

// TestExtensionChain covers the extensions a first move tries with one endorsement. Falling back to
// the committed own output abandons every later own milestone, which forks the own chain when a peer
// holds one of them (boot in slot 449377, Ryzen1 in 449820 on the live network). So the own milestones
// of the previous slot after the committed output come first, newest first, and the committed output
// last; the head (a pair of its own), branches, older slots and extensions already refused are left out.
func TestExtensionChain(t *testing.T) {
	const slot = 1000
	none := func(vertex.WrappedOutput) bool { return false }

	older := ownAt(slot-2, 104)    // a slot further back: never in the chain
	branchPrev := ownAt(slot-1, 0) // own branch of the previous slot
	committed := ownAt(slot-1, 9)  // the own output in the endorsed baseline
	vote := ownAt(slot-1, 104)
	final := ownAt(slot-1, 119)
	own := []vertex.WrappedOutput{older, branchPrev, committed, vote, final}

	t.Run("head is the final", func(t *testing.T) {
		require.Equal(t, []vertex.WrappedOutput{vote, committed}, extensionChain(own, &final, committed, slot, none))
	})
	t.Run("head is the own branch of the slot", func(t *testing.T) {
		ownBranch := ownAt(slot, 0)
		withBranch := append(append([]vertex.WrappedOutput{}, own...), ownBranch)
		require.Equal(t, []vertex.WrappedOutput{final, vote, committed}, extensionChain(withBranch, &ownBranch, committed, slot, none))
	})
	t.Run("no head", func(t *testing.T) {
		require.Equal(t, []vertex.WrappedOutput{final, vote, committed}, extensionChain(own, nil, committed, slot, none))
	})
	t.Run("refused extensions left out", func(t *testing.T) {
		refused := func(o vertex.WrappedOutput) bool { return o.VID == final.VID }
		require.Equal(t, []vertex.WrappedOutput{vote, committed}, extensionChain(own, nil, committed, slot, refused))
	})
	t.Run("committed is the newest: chain is the committed output alone", func(t *testing.T) {
		require.Equal(t, []vertex.WrappedOutput{final}, extensionChain(own, nil, final, slot, none))
	})
	t.Run("committed in an older slot: only the previous slot is tried", func(t *testing.T) {
		require.Equal(t, []vertex.WrappedOutput{final, vote, committed, older}, extensionChain(own, nil, older, slot, none))
	})
}

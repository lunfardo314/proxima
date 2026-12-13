package factory

import (
	"testing"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// TestReanchorable replays the shape of the slots own sequencers missed (2026-11-29, e.g. 357089): the
// own branch W of slot S wins the slot, but the first move M1 goes to another branch L, extending the own
// output of slot S-1, and M2 extends M1. The way back is a re-anchor on W, an own output of the slot, which
// the factory never tried, so the chain stayed on L for the rest of the slot. Re-anchoring on an own
// milestone of the head's lineage stays refused: it would fork the chain where the others build.
func TestReanchorable(t *testing.T) {
	const S = 1000
	milestone := func(ts base.LedgerTime, baseline *base.TransactionID) *vertex.WrappedTx {
		vid := vertex.WrapTxID(base.RandomTransactionID(true, 0, ts))
		vid.SetBaselineBranchIDNoLock(baseline)
		return vid
	}
	out := func(vid *vertex.WrappedTx) vertex.WrappedOutput { return vertex.WrappedOutput{VID: vid} }

	prevBranch := base.RandomTransactionID(true, 1, base.T(S-1, 0))
	pre := milestone(base.T(S-1, 100), &prevBranch) // own output of the previous slot
	own := vertex.WrapTxID(base.RandomTransactionID(true, 1, base.T(S, 0)))
	other := base.RandomTransactionID(true, 1, base.T(S, 0))
	require.True(t, own.IsBranchTransaction())
	ownID := own.ID()

	m1 := milestone(base.T(S, 10), &other) // first move, on the other branch
	m2 := milestone(base.T(S, 17), &other) // head, extends m1

	// an own output of an earlier slot: the re-anchor as before
	require.True(t, reanchorable(out(pre), m2, S))
	// the own branch, left behind on another lineage than the head: the way back
	require.True(t, reanchorable(out(own), m2, S))
	// an own milestone of the head's lineage: would fork the own chain there
	require.False(t, reanchorable(out(m1), m2, S))
	require.False(t, reanchorable(out(m2), m2, S))

	// a follower's first move on the own branch, left when the chain moved to the other: the way back too
	f1 := milestone(base.T(S, 9), &ownID)
	require.True(t, reanchorable(out(f1), m2, S))

	// no head in the slot, or an output of a later slot: nothing to return from
	require.False(t, reanchorable(out(own), nil, S))
	require.False(t, reanchorable(out(own), pre, S))
	require.False(t, reanchorable(out(milestone(base.T(S+1, 10), &other)), m2, S))
	// a milestone of the slot whose baseline is not known yet is not taken
	require.False(t, reanchorable(out(milestone(base.T(S, 12), nil)), m2, S))
}

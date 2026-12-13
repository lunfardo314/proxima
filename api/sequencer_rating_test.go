package api

import (
	"testing"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/stretchr/testify/require"
)

// TestDelegationRatings checks that the node-side delegation rating applies the
// wallet's filters for a delegation of RatingDelegationPROX and reports the
// draw: an inactive sequencer, one leaving delegators nothing, one under the
// minimum sequencer balance, a decommissioning one and one the delegation would
// lift above C2 are absent; the rest hold the positions 1..n with draw
// probabilities summing to 100, in proportion to their weights.
func TestDelegationRatings(t *testing.T) {
	id := func(b byte) base.ChainID {
		var ret base.ChainID
		ret[0] = b
		return ret
	}
	const prox = base.PROX
	const lrbSlot = 100
	const c1 = 100_000 * prox
	supply := uint64(c1 * txbuildercore.LotteryRangeDivisor)
	consts := &txbuildercore.Constants{SmallestAmountsPerBaseToken: prox, MinSequencerBalance: 10_000 * prox}
	candidates := []txbuildercore.SequencerCandidate{
		{ID: id(1), Slot: lrbSlot, Balance: 20_000 * prox, ShareLeft: 990},                                          // cut 10, factor 1
		{ID: id(2), Slot: lrbSlot - 1, Balance: 60_000 * prox, FrozenCoverage: 40_000 * prox, ShareLeft: 980},       // cut 20, at C1: factor 1.5
		{ID: id(3), Slot: lrbSlot, Balance: 195_000 * prox, ShareLeft: 990},                                         // lifted above C2
		{ID: id(4), Slot: lrbSlot - txbuildercore.ActiveSequencerSlots - 1, Balance: 20_000 * prox, ShareLeft: 999}, // inactive
		{ID: id(5), Slot: lrbSlot, Balance: 20_000 * prox, ShareLeft: 0},                                            // leaves nothing
		{ID: id(6), Slot: lrbSlot, Balance: 5_000 * prox, ShareLeft: 990},                                           // cannot freeze
		{ID: id(7), Slot: lrbSlot, Balance: 20_000 * prox, ShareLeft: 990, Decommissioning: true},                   // decommissioning
	}
	ratings := DelegationRatings(candidates, lrbSlot, supply, consts)
	require.Len(t, ratings, 2)
	for _, absent := range []byte{3, 4, 5, 6, 7} {
		require.NotContains(t, ratings, id(absent))
	}

	// the capital factor at C1 outweighs 10 promille of cut: 0.5 x 1.5 > 0.707
	r1, r2 := ratings[id(1)], ratings[id(2)]
	require.Equal(t, 1, r2.Position)
	require.Equal(t, 2, r1.Position)
	require.InDelta(t, 1.5, r2.CapitalFactor, 1e-9)
	require.InDelta(t, 1, r1.CapitalFactor, 1e-9)
	require.InDelta(t, 0.75, r2.Weight, 1e-6)
	require.InDelta(t, 0.7071, r1.Weight, 1e-4)
	require.InDelta(t, 100, r1.Probability+r2.Probability, 1e-9)
	require.InDelta(t, 100*0.75/(0.75+0.70711), r2.Probability, 1e-2)
}

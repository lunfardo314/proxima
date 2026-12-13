package txbuildercore

import (
	"math"
	"slices"
	"testing"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

func cand(idByte byte, share uint16, balance, frozen, fee uint64) SequencerCandidate {
	id := base.ChainID{}
	id[len(id)-1] = idByte
	return SequencerCandidate{ID: id, ShareLeft: share, Balance: balance, FrozenCoverage: frozen, MinimumFee: fee}
}

func last(r *RatedSequencer) byte { return r.ID[len(r.ID)-1] }

// withLife sets the chain's life: the output in slot 1000, the origin life-1
// slots earlier, and the transit count.
func withLife(c SequencerCandidate, life uint32, transits uint64) SequencerCandidate {
	c.Slot = 1000
	c.OriginSlot = c.Slot - life + 1
	c.Transits = transits
	return c
}

// The cut part of the delegation weight halves every DelegationCutHalfLife promille, and the
// integer table is 2^(-r/20) rounded, so every wallet and the node weigh alike without floats.
// However large the cut, an eligible candidate keeps a weight of at least 1.
func TestDelegationWeightCut(t *testing.T) {
	for r, w := range cutWeights {
		require.InDelta(t, math.Exp2(32-float64(r)/DelegationCutHalfLife), float64(w), 1, "cut %d", r)
	}
	weightAt := func(cut uint16) int64 { return DelegationWeight(&SequencerCandidate{ShareLeft: 1000 - cut}) }
	one := int64(1<<32) * CapitalFactorOne
	require.Equal(t, one, weightAt(0))
	require.Equal(t, one/2, weightAt(DelegationCutHalfLife))
	require.Equal(t, one/4, weightAt(2*DelegationCutHalfLife))
	require.InDelta(t, 0.7071, float64(weightAt(10))/float64(one), 1e-4)
	require.InDelta(t, 0.1768, float64(weightAt(50))/float64(one), 1e-4)
	require.Equal(t, int64(1), weightAt(999))
}

// The capital factor is the slope of the lottery curve floored at 1: 1 up to C1/2, rising
// linearly to 1.5 at C1, 1 above C1. Frozen coverage counts as capital, and without C1 the
// factor is 1 for everyone.
func TestCapitalFactor(t *testing.T) {
	const c1 = 1_000_000_000
	at := func(balance, frozen uint64) uint64 {
		return (&SequencerCandidate{Balance: balance, FrozenCoverage: frozen, C1: c1}).CapitalFactor()
	}
	require.EqualValues(t, CapitalFactorOne, at(0, 0), "a newcomer weighs 1")
	require.EqualValues(t, CapitalFactorOne, at(c1/2, 0))
	require.EqualValues(t, CapitalFactorOne*5/4, at(c1/2, c1/4))
	require.EqualValues(t, CapitalFactorOne*3/2, at(c1, 0), "most just below C1")
	require.EqualValues(t, CapitalFactorOne, at(c1+1, 0))
	require.EqualValues(t, CapitalFactorOne, at(2*c1, 0))
	require.EqualValues(t, CapitalFactorOne, (&SequencerCandidate{Balance: c1}).CapitalFactor(), "C1 unknown")
}

// The draw order is weight descending, ties by chain ID, whatever order the candidates come in.
// The shape of the network of 2026-12-11: price dominates, but a sequencer just below C1 at a
// 10 promille cut outweighs a newcomer at 1 promille, and a 50 promille cut weighs under a fifth
// of the cheapest.
func TestWeighDelegationTargets(t *testing.T) {
	const c1 = 1_000_000_000
	at := func(id byte, cut uint16, capital uint64) SequencerCandidate {
		c := cand(id, 1000-cut, capital, 0, 0)
		c.C1 = c1
		return c
	}
	c := []SequencerCandidate{
		at(1, 1, c1/10),   // cheapest, small capital: 0.966
		at(2, 10, c1),     // near C1: 0.707 x 1.5 = 1.061
		at(3, 50, c1/10),  // 0.177
		at(4, 30, 3*c1/2), // in the efficient range: 0.354
		at(5, 30, c1/10),  // ties with 4, larger chain ID
	}
	order := func(w []WeightedSequencer) []byte {
		ret := make([]byte, len(w))
		for i := range w {
			ret[i] = w[i].ID[len(w[i].ID)-1]
		}
		return ret
	}
	w := WeighDelegationTargets(c)
	require.Equal(t, []byte{2, 1, 4, 5, 3}, order(w))
	require.Equal(t, w[2].Weight, w[3].Weight)
	require.Less(t, 5*w[4].Weight, w[1].Weight)

	slices.Reverse(c)
	require.Equal(t, []byte{2, 1, 4, 5, 3}, order(WeighDelegationTargets(c)), "deterministic")
}

// The weighted draw hands out TotalWeight tickets, each candidate holding as many as its weight.
func TestDrawWeighted(t *testing.T) {
	w := []WeightedSequencer{
		{SequencerCandidate: cand(1, 900, 0, 0, 0), Weight: 3},
		{SequencerCandidate: cand(2, 900, 0, 0, 0), Weight: 2},
		{SequencerCandidate: cand(3, 900, 0, 0, 0), Weight: 1},
	}
	hits := map[byte]int{}
	for r := int64(0); r < 6; r++ {
		got := DrawWeighted(w, func(n int64) int64 {
			require.EqualValues(t, 6, n)
			return r
		})
		hits[got.ID[len(got.ID)-1]]++
	}
	require.Equal(t, map[byte]int{1: 3, 2: 2, 3: 1}, hits)
}

// The tag-along criteria are the minimum fee ascending, counted five times,
// the balance once, the transits and the transit rate, both capped at the
// median, twice each;
// the share and the frozen coverage play no part.
func TestRateSequencersTagAlong(t *testing.T) {
	c := []SequencerCandidate{
		withLife(cand(1, 0, 100, 0, 500), 10, 10),    // fee 2, balance 2, transits 10 -> 3, rate 1, the median -> 5*2+2+2*3+2*1 = 20
		withLife(cand(2, 0, 1000, 0, 500), 400, 200), // fee 2, balance 1, transits 200, above the median -> 1, rate 1/2 -> 5*2+1+2*1+2*3 = 19
		withLife(cand(3, 0, 10, 0, 100), 100, 100),   // fee 1, balance 3, transits 100, the median -> 1, rate 1, the median -> 5*1+3+2*1+2*1 = 12
	}
	rated := RateSequencers(c, TagAlongCriteria)
	require.Equal(t, byte(3), last(&rated[0]))
	require.Equal(t, 12, rated[0].Rating)
	require.Equal(t, byte(2), last(&rated[1]))
	require.Equal(t, 19, rated[1].Rating)
	require.Equal(t, byte(1), last(&rated[2]))
	require.Equal(t, 20, rated[2].Rating)
}

// The transit rate is compared exactly, and a chain whose output and origin
// share a slot has a life of one slot, not zero.
func TestTransitRateCompare(t *testing.T) {
	half := withLife(cand(1, 0, 0, 0, 0), 1000, 500)
	third := withLife(cand(2, 0, 0, 0, 0), 999, 333)
	require.True(t, higherTransitRate(&half, &third))
	require.False(t, higherTransitRate(&third, &half))
	require.False(t, higherTransitRate(&half, &half))

	fresh := withLife(cand(3, 0, 0, 0, 0), 1, 0)
	require.Equal(t, uint64(1), fresh.LifeSlots())
	require.True(t, higherTransitRate(&third, &fresh))
}

// Under the transit rate, capped at the median, every candidate at least as
// good as the median one (position (n-1)/2 of the best-first order) ranks 1,
// however far above it; below the median the ranks continue by position,
// equals sharing a rank as usual.
func TestTransitRateCappedAtMedian(t *testing.T) {
	rateOnly := []Criterion{{"transit rate", 1, higherTransitRate, true}}
	c := []SequencerCandidate{
		withLife(cand(1, 0, 0, 0, 0), 100, 4000), // 40 per slot, pace turned down
		withLife(cand(2, 0, 0, 0, 0), 100, 900),  // 9
		withLife(cand(3, 0, 0, 0, 0), 100, 800),  // 8, the median of five
		withLife(cand(4, 0, 0, 0, 0), 100, 400),  // 4, down half its life
		withLife(cand(5, 0, 0, 0, 0), 100, 400),  // 4
	}
	byID := map[byte]int{}
	for _, r := range RateSequencers(c, rateOnly) {
		byID[last(&r)] = r.Ranks[0]
	}
	require.Equal(t, map[byte]int{1: 1, 2: 1, 3: 1, 4: 4, 5: 4}, byID)

	// of two, the median is the better one: the other still ranks below it
	two := RateSequencers(c[2:4], rateOnly)
	require.Equal(t, []int{1, 2}, []int{two[0].Ranks[0], two[1].Ranks[0]})
}

// The tag-along draw is linear in position: of N(N+1)/2 tickets the best holds N, the
// worst one. Every ticket lands on exactly one candidate. Here the fees tie and the balance orders.
func TestDrawSequencer(t *testing.T) {
	c := []SequencerCandidate{cand(1, 900, 3, 0, 0), cand(2, 900, 2, 0, 0), cand(3, 900, 1, 0, 0)}
	rated := RateSequencers(c, TagAlongCriteria)
	require.Equal(t, 6, DrawWeightTotal(len(rated)))

	hits := map[byte]int{}
	for r := 0; r < 6; r++ {
		got := DrawSequencer(rated, func(n int) int {
			require.Equal(t, 6, n)
			return r
		})
		hits[last(got)]++
	}
	require.Equal(t, map[byte]int{1: 3, 2: 2, 3: 1}, hits)

	single := RateSequencers(c[:1], TagAlongCriteria)
	require.Equal(t, byte(1), last(DrawSequencer(single, func(n int) int { return 0 })))
}

// A delegation candidate must leave something, keep a cut itself, and leave at least the wallet's
// floor; activity is measured from the LRB slot.
func TestDelegationCandidatesAndActivity(t *testing.T) {
	c := []SequencerCandidate{cand(1, 0, 1, 0, 0), cand(2, 500, 1, 0, 0), cand(3, 900, 1, 0, 0), cand(4, 1000, 1, 0, 0)}
	require.Len(t, DelegationCandidates(c, 0, 0), 2, "neither the one keeping everything nor the one keeping nothing")
	require.Len(t, DelegationCandidates(c, 900, 0), 1)
	require.Len(t, DelegationCandidates(c, 901, 0), 0)

	s := SequencerCandidate{Slot: 100}
	require.True(t, s.Active(100))
	require.True(t, s.Active(100+ActiveSequencerSlots))
	require.False(t, s.Active(101+ActiveSequencerSlots))
}

// A delegation is not placed where it lifts the target above C2, unless every target is there.
func TestWithinLotteryRange(t *testing.T) {
	const c1 = 1000
	at := func(id byte, capital uint64) SequencerCandidate {
		c := cand(id, 500, capital, 0, 0)
		c.C1 = c1
		return c
	}
	c := []SequencerCandidate{at(1, 1500), at(2, 1900), at(3, 2500)}
	require.Len(t, WithinLotteryRange(c, 100), 2, "the one already above C2 is left out")
	require.Len(t, WithinLotteryRange(c, 200), 1, "the one the delegation would lift above C2 too")
	require.Len(t, WithinLotteryRange(c, 1000), 3, "none stays within: all are kept")
}

// The max_frozen bound: absent is unlimited, 0 leaves no room, and a bound
// already reached (as right after it is lowered) leaves none either. A known
// amount must fit in what is left.
func TestDelegationCandidatesMaxFrozen(t *testing.T) {
	bound := func(v uint64) *uint64 { return &v }
	unlimited := cand(1, 500, 1, 0, 0)
	unlimited.FrozenCoverage = 1_000_000
	zero := cand(2, 500, 1, 0, 0)
	zero.MaxFrozen = bound(0)
	room := cand(3, 500, 1, 0, 0)
	room.MaxFrozen, room.FrozenCoverage = bound(1000), 400
	full := cand(4, 500, 1, 0, 0)
	full.MaxFrozen, full.FrozenCoverage = bound(1000), 1200

	require.True(t, unlimited.HasRoomFor(1<<60))
	require.False(t, zero.HasRoomFor(0))
	require.True(t, room.HasRoomFor(0))
	require.True(t, room.HasRoomFor(600))
	require.False(t, room.HasRoomFor(601))
	require.False(t, full.HasRoomFor(0))

	c := []SequencerCandidate{unlimited, zero, room, full}
	require.Len(t, DelegationCandidates(c, 0, 0), 2, "without an amount: the unlimited one and the one with room")
	require.Len(t, DelegationCandidates(c, 0, 600), 2)
	require.Len(t, DelegationCandidates(c, 0, 601), 1, "only the unlimited one takes more than the room left")
}

// The count cap: a count cap of 0 leaves no room for any amount; a positive one
// is full only when every epoch a freeze can reach holds the cap, counted by the
// epoch each frozen delegation's freeze ends in.
func TestFreezeEpochsFull(t *testing.T) {
	zero := uint32(0)
	c0 := cand(1, 500, 1, 0, 0)
	c0.MaxFrozenDelegations = &zero
	require.False(t, c0.HasRoomFor(0))
	require.Len(t, DelegationCandidates([]SequencerCandidate{c0}, 0, 0), 0)

	consts := &Constants{DelegationEpochSlots: 600, DelegationMaxFrozenEpochs: 3}
	target := base.ChainID{} // epoch offset 0: slot 1000 is in epoch 2, which ends at slot 1200
	const slot = 1000
	frozen := func(lastEpoch uint32) *DelegationOutputView {
		return &DelegationOutputView{Target: target, State: DelegateLockStateFrozen, LastFrozenEpoch: lastEpoch}
	}
	// reachable epochs are 2, 3, 4; two delegations end in each
	ds := []*DelegationOutputView{frozen(2), frozen(2), frozen(3), frozen(3), frozen(4), frozen(4)}
	require.True(t, consts.FreezeEpochsFull(target, ds, 2, slot))
	require.False(t, consts.FreezeEpochsFull(target, ds, 3, slot), "every epoch has room for one more")
	require.False(t, consts.FreezeEpochsFull(target, ds[:5], 2, slot), "epoch 4 has room")

	// a freeze already over, one ending beyond reach and one to another sequencer do not count
	other := frozen(4)
	other.Target[0] = 1
	more := append(ds[:5:5], frozen(1), frozen(5), other)
	require.False(t, consts.FreezeEpochsFull(target, more, 2, slot))
}

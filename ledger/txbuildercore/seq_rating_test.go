package txbuildercore

import (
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

// Ranks under the three delegation criteria: the share left descending (the cut ascending), counted
// twice, the uptime descending and the range fit descending, once each. Equal values share the rank
// of the first of them, and the list comes back best first.
func TestRateSequencersDelegation(t *testing.T) {
	const c1 = 1_000_000_000 // 1000 PROX; a delegation of 1 PROX is a small step on the curve
	withUptime := func(c SequencerCandidate, uptime uint32) SequencerCandidate {
		c.Uptime, c.C1 = uptime, c1
		return c
	}
	c := []SequencerCandidate{
		withUptime(cand(1, 900, c1/10, 0, 0), 300),   // cut 1, uptime 3, below the range: fit 0.6 -> 2
		withUptime(cand(2, 900, c1+c1/2, 0, 0), 360), // cut 1, uptime 1, inside the range: fit 1 -> 1
		withUptime(cand(3, 800, 3*c1, 0, 0), 360),    // cut 3, uptime 1, above the range: fit 1/2 -> 3
	}
	rated := RateSequencers(c, DelegationCriteria(0))
	require.Len(t, rated, 3)

	byID := map[byte]RatedSequencer{}
	for _, r := range rated {
		byID[last(&r)] = r
	}
	require.Equal(t, []int{1, 3, 2}, byID[1].Ranks)
	require.Equal(t, []int{1, 1, 1}, byID[2].Ranks)
	require.Equal(t, []int{3, 1, 3}, byID[3].Ranks)
	require.Equal(t, 2*1+3+2, byID[1].Rating)
	require.Equal(t, 2*1+1+1, byID[2].Rating)
	require.Equal(t, 2*3+1+3, byID[3].Rating)

	require.Equal(t, []byte{2, 1, 3}, []byte{last(&rated[0]), last(&rated[1]), last(&rated[2])})
	require.Equal(t, []int{3, 2, 1}, []int{rated[0].Weight, rated[1].Weight, rated[2].Weight})
}

// The range fit follows the curve: inside [C1, C2] a delegation adds its full amount, below C1 less
// than itself, above C2 half of it.
func TestRangeFit(t *testing.T) {
	const c1 = 1_000_000_000
	at := func(capital uint64) SequencerCandidate { return SequencerCandidate{Balance: capital, C1: c1} }
	inside, below, above := at(c1+c1/2), at(c1/10), at(3*c1)
	const d = 1_000_000
	require.EqualValues(t, d, inside.RangeFit(d))
	require.Less(t, below.RangeFit(d), uint64(d))
	require.EqualValues(t, d/2, above.RangeFit(d))
	// without C1 the fit is 0 for everyone and decides nothing
	require.Zero(t, (&SequencerCandidate{Balance: c1}).RangeFit(d))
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

// The draw is linear in position: of N(N+1)/2 tickets the best holds N, the
// worst one. Every ticket lands on exactly one candidate.
func TestDrawSequencer(t *testing.T) {
	c := []SequencerCandidate{cand(1, 900, 3, 0, 0), cand(2, 900, 2, 0, 0), cand(3, 900, 1, 0, 0)}
	rated := RateSequencers(c, DelegationCriteria(0))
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

	single := RateSequencers(c[:1], DelegationCriteria(0))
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

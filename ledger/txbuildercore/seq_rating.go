package txbuildercore

import (
	"bytes"
	"math/bits"
	"sort"

	"github.com/lunfardo314/proxima/ledger/base"
)

// Sequencer rating: how a wallet chooses a delegation or tag-along target
// among the sequencers it does not know. Spec: kb/sequencer_rating.md.
//
// Each criterion sorts the candidates; a candidate's rank under it is its
// 1-based position, equals sharing the rank of the first of them. The rating
// is the weighted sum of the ranks, smaller is better; the price criterion
// weighs as much as all the others together, so that they cannot outvote the
// price. The draw is over the list sorted
// by rating, linear in position, so the best is drawn N times as often as the
// worst and nobody eligible is ever left out. Rank sums are scale free: a
// balance in the billions and a share in promille mix without units, and one
// absurd value moves its owner by one rank.

// ActiveSequencerSlots is how many slots older than the LRB the sequencer
// output in the LRB state may be for the sequencer to count as active, i.e.
// worth handing tokens to. Judged on settled milestones, not on what the
// node's tippool has seen: a milestone that never settles serves nobody.
const ActiveSequencerSlots = 5

// SequencerCandidate is what the rating reads off one sequencer output in
// the LRB state.
type SequencerCandidate struct {
	ID   base.ChainID
	Name string
	// Slot of the sequencer output, i.e. of the last settled milestone.
	Slot uint32
	// OriginSlot and Transits are the chain constraint's origin slot and
	// transition counter, both enforced by the ledger.
	OriginSlot     uint32
	Transits       uint64
	Balance        uint64
	FrozenCoverage uint64 // cumulative total frozen by the delegations on this sequencer
	// MinBalance is the ledger's minimum sequencer balance (Constants.MinSequencerBalance):
	// below it the sequencer freezes no delegation afresh (CanFreeze), so it is no target for
	// a new or unfrozen delegation; a frozen one it still tops up.
	MinBalance uint64
	// MinCoverage is the coverage path of the same bound from library upgrade 7
	// (Constants.MinSequencerCoverage): own balance plus frozen coverage. 0 before it.
	MinCoverage uint64
	// ShareLeft is what the sequencer leaves a delegator of the delegation's
	// inflation, in promille: 1000 minus the sequencer's own cut.
	ShareLeft    uint16
	MinimumFee   uint64 // minimum tag-along fee
	MinimumTopUp uint64 // smallest top-up request taken, the floor MinimumTopUpAmount applied
	// MaxFrozen is the sequencer's bound on its frozen coverage (max_frozen in
	// its data), nil when unlimited. 0 means it freezes nothing.
	MaxFrozen *uint64
	// MaxFrozenDelegations is the sequencer's per-epoch freeze cap
	// (max_frozen_delegations in its data), nil when it keeps the default.
	// 0 means it freezes nothing.
	MaxFrozenDelegations *uint32
	// Uptime is the number of the last UptimeWindowSlots slots in which the sequencer had an
	// ordinary milestone in the agreed history, counted by the node (kb/library_upgrade9.md).
	Uptime uint32
	// C1 is the lower end of the lottery's efficient range of capital, from the LRB supply
	// (LotteryC1); 0 when unknown, which leaves the range fit without effect.
	C1 uint64
	// Bootstrap is set when the output was produced by a bootstrap transaction: a milestone
	// on an explicit baseline, which a sequencer issues while it sees no branches. Settled in
	// a branching network it is the sign of a node that is stuck or mis-clocked, not of one
	// at work.
	Bootstrap bool
	// Decommissioning and AltTarget are the decommissioning hints of the sequencer data
	// (kb/seq_decommission.md): a decommissioning sequencer is no delegation target, and
	// AltTarget, nil when none, is the one its controller suggests instead.
	Decommissioning bool
	AltTarget       *base.ChainID
}

// Active reports whether the candidate's last settled milestone lies within
// ActiveSequencerSlots of the LRB and is not a bootstrap transaction.
func (c *SequencerCandidate) Active(lrbSlot uint32) bool {
	return !c.Bootstrap && c.Slot+ActiveSequencerSlots >= lrbSlot
}

// Down reports whether the candidate has been inactive for more than one delegation epoch:
// its output in the LRB state is more than epochSlots older than the LRB. A sequencer down
// that long has its alt_target followed (kb/seq_decommission.md).
func (c *SequencerCandidate) Down(lrbSlot, epochSlots uint32) bool {
	return c.Slot+epochSlots < lrbSlot
}

// HasRoomFor reports whether the sequencer's max_frozen bound leaves room to
// freeze amount on top of what it holds frozen; amount 0 asks only whether any
// room is left. The frozen coverage is read off the LRB state and moves as
// freezes run out, so this is an estimate: the sequencer's own check is the
// one that holds.
//
// A per-epoch count cap of 0 leaves no room either. A count cap above 0 is
// checked separately, for the chosen target only, by FreezeEpochsFull: it needs
// the delegations addressed to the sequencer, not just its output.
func (c *SequencerCandidate) HasRoomFor(amount uint64) bool {
	if c.MaxFrozenDelegations != nil && *c.MaxFrozenDelegations == 0 {
		return false
	}
	if c.MaxFrozen == nil {
		return true
	}
	if c.FrozenCoverage >= *c.MaxFrozen {
		return false
	}
	return amount <= *c.MaxFrozen-c.FrozenCoverage
}

// CanFreeze reports whether the sequencer holds the ledger's minimum sequencer balance or, from
// library upgrade 7, its minimum coverage, under both of which the ledger refuses it a fresh freeze:
// a delegation to it is never frozen. The coverage is the one read off the LRB state; the ledger
// counts the delegation being frozen too, so this errs on the side of refusing.
func (c *SequencerCandidate) CanFreeze() bool {
	if c.Balance >= c.MinBalance {
		return true
	}
	return c.MinCoverage > 0 && c.Balance+c.FrozenCoverage >= c.MinCoverage
}

// Criterion orders candidates, best first; its rank enters the rating
// multiplied by Weight.
type Criterion struct {
	Name   string
	Weight int
	// better reports whether a is strictly better than b
	better func(a, b *SequencerCandidate) bool
	// cappedAtMedian: every candidate at least as good as the median one
	// ranks first, so the criterion separates only the worse half
	cappedAtMedian bool
}

// UptimeWindowSlots is the window of the uptime criterion.
const UptimeWindowSlots = 360

// DelegationCriteria for a delegation of amount (kb/library_upgrade9.md): the cut, the share of
// the delegation's inflation the sequencer keeps, the smaller the better and weighing as much as
// the other two together; the uptime; and the range fit, the marginal efficiency of the lottery's
// curve for the delegation at the target's capital. A caller placing no known amount passes 0:
// the fit is then taken for 1 PROX.
func DelegationCriteria(amount uint64) []Criterion {
	d := max(amount, 1_000_000)
	return []Criterion{
		{"cut", 2, func(a, b *SequencerCandidate) bool { return a.ShareLeft > b.ShareLeft }, false},
		{"uptime", 1, func(a, b *SequencerCandidate) bool { return a.Uptime > b.Uptime }, false},
		{"range fit", 1, func(a, b *SequencerCandidate) bool { return a.RangeFit(d) > b.RangeFit(d) }, false},
	}
}

// RangeFit is g(x+d) - g(x), x the candidate's capital (own balance plus frozen coverage): what a
// delegation of d adds to its weight in the lottery. Compared among candidates for the same d, it
// orders them by the marginal efficiency (g(x+d) - g(x)) / d.
func (c *SequencerCandidate) RangeFit(d uint64) uint64 {
	x := c.Balance + c.FrozenCoverage
	return LotteryCurve(x+d, c.C1) - LotteryCurve(x, c.C1)
}

// TagAlongCriteria: the fee the wallet pays on every transaction, the
// balance and the liveness experience.
var TagAlongCriteria = []Criterion{
	{"minimum fee", 5, func(a, b *SequencerCandidate) bool { return a.MinimumFee < b.MinimumFee }, false},
	{"balance", 1, moreBalance, false},
	{"transits", 2, moreTransits, true},
	{"transit rate", 2, higherTransitRate, true},
}

func moreBalance(a, b *SequencerCandidate) bool { return a.Balance > b.Balance }

// moreTransits compares the transit count. It is capped at the median like the
// rate: both grow with the node's pace as much as with its uptime, and uncapped
// a node climbs them by issuing milestones more often.
func moreTransits(a, b *SequencerCandidate) bool { return a.Transits > b.Transits }

// LifeSlots is the chain's life span in slots up to the candidate's output,
// both ends counted, so never zero.
func (c *SequencerCandidate) LifeSlots() uint64 {
	if c.Slot < c.OriginSlot {
		return 1
	}
	return uint64(c.Slot-c.OriginSlot) + 1
}

// higherTransitRate compares Transits/LifeSlots as cross-multiplied
// fractions in 128 bits, no division. The rate is uptime times milestone
// frequency, and the frequency follows the network's load and the node's
// pace, so the criterion is capped at the median of the candidates: it ranks
// a chain with gaps in its life below the typical one, and lets nobody pass
// the typical one by issuing milestones more often.
func higherTransitRate(a, b *SequencerCandidate) bool {
	la, lb := a.LifeSlots(), b.LifeSlots()
	hiA, loA := bits.Mul64(a.Transits, lb)
	hiB, loB := bits.Mul64(b.Transits, la)
	return hiA > hiB || (hiA == hiB && loA > loB)
}

// RatedSequencer is a candidate with its ranks, one per criterion in the
// order given, their weighted sum and its draw weight.
type RatedSequencer struct {
	SequencerCandidate
	Ranks  []int
	Rating int
	Weight int
}

// RateSequencers ranks the candidates under each criterion and returns them
// in draw order: rating ascending, ties by chain ID, so every wallet sees the
// same list. The candidate in position p of N carries weight N-p+1.
func RateSequencers(candidates []SequencerCandidate, criteria []Criterion) []RatedSequencer {
	n := len(candidates)
	rated := make([]RatedSequencer, n)
	for i, c := range candidates {
		rated[i] = RatedSequencer{SequencerCandidate: c, Ranks: make([]int, len(criteria))}
	}
	order := make([]int, n)
	for j, crit := range criteria {
		for i := range order {
			order[i] = i
		}
		sort.SliceStable(order, func(x, y int) bool {
			return crit.better(&candidates[order[x]], &candidates[order[y]])
		})
		var median *SequencerCandidate
		if crit.cappedAtMedian && n > 0 {
			median = &candidates[order[(n-1)/2]]
		}
		// competition ranking: equals share the rank of the first of them
		for pos, i := range order {
			rank := pos + 1
			switch {
			case median != nil && !crit.better(median, &candidates[i]):
				rank = 1
			case pos > 0 && !crit.better(&candidates[order[pos-1]], &candidates[i]):
				rank = rated[order[pos-1]].Ranks[j]
			}
			rated[i].Ranks[j] = rank
			rated[i].Rating += rank * crit.Weight
		}
	}
	sort.Slice(rated, func(x, y int) bool {
		if rated[x].Rating != rated[y].Rating {
			return rated[x].Rating < rated[y].Rating
		}
		return bytes.Compare(rated[x].ID[:], rated[y].ID[:]) < 0
	})
	for p := range rated {
		rated[p].Weight = n - p
	}
	return rated
}

// DrawWeightTotal is the sum of the draw weights of a rated list of n.
func DrawWeightTotal(n int) int {
	return n * (n + 1) / 2
}

// DrawSequencer draws one of the rated list in proportion to the weights;
// draw(n) returns a number in [0, n). The list must not be empty.
func DrawSequencer(rated []RatedSequencer, draw func(n int) int) *RatedSequencer {
	r := draw(DrawWeightTotal(len(rated)))
	for i := range rated {
		if r < rated[i].Weight {
			return &rated[i]
		}
		r -= rated[i].Weight
	}
	return &rated[len(rated)-1]
}

// DelegationCandidates keeps the candidates a delegation may go to: those
// leaving a delegator something but keeping a cut themselves, since a rating
// favouring a cut of 0 would favour running at a loss, and at least minimumCut promille when the
// delegation is built at a fixed cut (a target leaving less would never
// freeze it), and whose max_frozen bound leaves room for amount. A decommissioning
// sequencer is left out. A price
// taker passes cut 0; a caller not placing a known amount passes amount 0.
func DelegationCandidates(candidates []SequencerCandidate, minimumCut uint16, amount uint64) []SequencerCandidate {
	ret := make([]SequencerCandidate, 0, len(candidates))
	for _, c := range candidates {
		if !c.Decommissioning && c.ShareLeft > 0 && c.ShareLeft < 1000 && c.ShareLeft >= minimumCut && c.CanFreeze() && c.HasRoomFor(amount) {
			ret = append(ret, c)
		}
	}
	return ret
}

// WithinLotteryRange keeps the candidates a delegation of amount does not take above C2, the upper
// end of the lottery's efficient range (kb/library_upgrade9.md); all of them when none would stay
// within it, so a delegation is never left without a target. Candidates without C1 are kept.
func WithinLotteryRange(candidates []SequencerCandidate, amount uint64) []SequencerCandidate {
	ret := make([]SequencerCandidate, 0, len(candidates))
	for _, c := range candidates {
		if c.C1 == 0 || c.Balance+c.FrozenCoverage+amount <= 2*c.C1 {
			ret = append(ret, c)
		}
	}
	if len(ret) == 0 {
		return candidates
	}
	return ret
}

// FeeAtMost keeps the candidates whose minimum tag-along fee is at most maxFee.
// The rating only ranks a high fee last and the draw leaves nobody out, so a
// wallet paying a drawn target a fee filters by its own ceiling first.
func FeeAtMost(candidates []SequencerCandidate, maxFee uint64) []SequencerCandidate {
	ret := make([]SequencerCandidate, 0, len(candidates))
	for _, c := range candidates {
		if c.MinimumFee <= maxFee {
			ret = append(ret, c)
		}
	}
	return ret
}

// FreezeEpochsFull reports whether the target sequencer can freeze nothing more
// at slot under its per-epoch count cap: every epoch a freeze can run to, from
// the slot's epoch on for the maximum number of frozen epochs, already holds
// capPerEpoch delegations frozen until it. delegations are those addressed to the
// target; the frozen ones are counted by the epoch their freeze ends in, as the
// sequencer counts them. It sees only settled freezes, not those the sequencer
// has in flight, so it can say "not full" a little too often, never the reverse.
func (c *Constants) FreezeEpochsFull(target base.ChainID, delegations []*DelegationOutputView, capPerEpoch, slot uint32) bool {
	txEpoch := c.EpochFromSlotDirect(target, slot, c.DelegationEpochSlots)
	count := make([]uint32, c.DelegationMaxFrozenEpochs)
	for _, d := range delegations {
		if d.Target != target || !d.IsInFrozenSlot(slot, c) {
			continue
		}
		if i := d.LastFrozenEpoch - txEpoch; d.LastFrozenEpoch >= txEpoch && i < uint32(len(count)) {
			count[i]++
		}
	}
	for _, n := range count {
		if n < capPerEpoch {
			return false
		}
	}
	return true
}

package ledger

import (
	"encoding/binary"
	"math/big"
	"math/bits"

	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/util/vrf"
)

// The tie-break between branches of equal coverage from library upgrade 7: a branch b ranks by
// T = sigma x u - B, u its VRF output read as a fraction, B the bonus it chose, so a smaller bonus
// has a better chance and the bonus settles where competition puts it.

// TieBreakOffset keeps the score term non-negative: twice the largest bonus, since a consumed
// baseline sequencer output has its bonus taken out twice (once from the counted amount, once
// as the bid).
const TieBreakOffset = 2 * 5_000_000

// BranchTieBreakDraw is U, the first 8 bytes big-endian of the VRF output of the branch whose
// stem output is given; u = U / 2^64. 0 for a stem without a proof (genesis).
func BranchTieBreakDraw(stem *Output) uint64 {
	stemLock, ok := stem.StemLock()
	if !ok || len(stemLock.VRFProof) == 0 {
		return 0
	}
	beta, err := vrf.ProofToHash(stemLock.VRFProof)
	if err != nil || len(beta) < 8 {
		return 0
	}
	return binary.BigEndian.Uint64(beta[:8])
}

// TieBreakKey is sigma x u - B shifted by the largest bonus to stay non-negative: the order of
// branches of equal coverage, the larger first.
func TieBreakKey(sigma, draw, bonus uint64) uint64 {
	hi, _ := bits.Mul64(sigma, draw)
	return hi + TieBreakOffset/2 - min(bonus, TieBreakOffset/2)
}

// TieBreakScoreTerm is what the baseline branch adds to the score of a milestone built on it:
// sigma x u - B plus TieBreakOffset, less B once more when the baseline's sequencer output is
// consumed in the milestone's past cone, whose counted amount then holds the bonus. Consuming the
// output therefore never changes the score.
func TieBreakScoreTerm(sigma, draw, bonus uint64, consumed bool) uint64 {
	hi, _ := bits.Mul64(sigma, draw)
	bonus = min(bonus, TieBreakOffset/2)
	ret := hi + TieBreakOffset - bonus
	if consumed {
		ret -= bonus
	}
	return ret
}

// The gate and the lottery of library upgrade 9 (kb/library_upgrade9.md, Annex A): a branch is
// eligible when its draw U, to 24 bits, is below a threshold proportional to its curved capital,
// opened by low participation and by empty slots before it; the eligible branch with the smallest
// U/g wins. Integers only, capital in units of 2^20 motes, so that every node admits and ranks
// branches alike and the ledger computes the gate in 64 bits.

// lotteryQuantumBits is the capital quantum of Annex A, 2^20 motes.
const lotteryQuantumBits = 20

// LotteryC1q is C1 = supply/110 in capital quanta.
func LotteryC1q(supply uint64) uint64 {
	return txbuildercore.LotteryC1(supply) >> lotteryQuantumBits
}

// LotteryGq is the curved weight of capital, both in capital quanta (Annex A.2).
func LotteryGq(capital, c1q uint64) uint64 {
	return txbuildercore.LotteryCurve(capital>>lotteryQuantumBits, c1q)
}

// BranchGateThreshold is θ of Annex A.3 for a branch of the given capital on a parent of the given
// supply and total coverage, gap empty slots before it; noGate when the gate does not apply.
func BranchGateThreshold(capital, supply, totalCoverage uint64, gap uint32) (theta uint64, noGate bool) {
	sq, tcq := supply>>lotteryQuantumBits, totalCoverage>>lotteryQuantumBits
	if 5*tcq <= 6*sq || gap >= 4 {
		return 0, true
	}
	c1q := LotteryC1q(supply)
	if c1q == 0 {
		return 0, true
	}
	theta = min(14*LotteryGq(capital, c1q)<<24/(100*c1q), 1<<24)
	if !BranchGateFullParticipation(supply, totalCoverage) {
		theta = theta * 2 * sq / (5*tcq - 6*sq)
	}
	return theta << gap, false
}

// BranchGateFullParticipation tells whether participation, half the total coverage over the supply, is
// at least the 80% below which the gate loosens (Annex A.3).
func BranchGateFullParticipation(supply, totalCoverage uint64) bool {
	return 5*(totalCoverage>>lotteryQuantumBits) >= 8*(supply>>lotteryQuantumBits)
}

// BranchGatePasses tells whether a branch with draw U passes the gate (Annex A.3).
func BranchGatePasses(u, capital, supply, totalCoverage uint64, gap uint32) bool {
	theta, noGate := BranchGateThreshold(capital, supply, totalCoverage, gap)
	return noGate || u>>40 < theta
}

// LotteryTerm is T = σ·ĝ·2^64 / (ĝ·2^64 + U·Ĉ1), 0 when ĝ is 0 (Annex A.4): the larger, the
// smaller U/ĝ. Exact, in arbitrary precision.
func LotteryTerm(sigma, u, gq, c1q uint64) uint64 {
	if gq == 0 {
		return 0
	}
	g := new(big.Int).Lsh(new(big.Int).SetUint64(gq), 64)
	num := new(big.Int).Mul(new(big.Int).SetUint64(sigma), g)
	den := new(big.Int).Add(g, new(big.Int).Mul(new(big.Int).SetUint64(u), new(big.Int).SetUint64(c1q)))
	return num.Quo(num, den).Uint64()
}

// LotteryRank is a branch's place in the lottery: whether it passes the gate with the node's
// capital (capped by the parent's state), its term, draw and curved weight.
type LotteryRank struct {
	Eligible bool
	T, U, G  uint64
}

// NewLotteryRank is the rank of a branch with draw u and lottery capital x on a parent of the given
// supply and total coverage, gap empty slots before it.
func NewLotteryRank(sigma, u, x, supply, totalCoverage uint64, gap uint32) LotteryRank {
	c1q := LotteryC1q(supply)
	gq := LotteryGq(x, c1q)
	ret := LotteryRank{
		Eligible: BranchGatePasses(u, x, supply, totalCoverage, gap),
		U:        u,
		G:        gq,
	}
	// a branch that does not pass the gate with this capital, the bootstrap chain's or one passing
	// only with an uncapped capital, wins only by a lead in score: its term is 0
	if ret.Eligible {
		ret.T = LotteryTerm(sigma, u, gq, c1q)
	}
	return ret
}

// Compare orders two lottery ranks of branches with equal scores: +1 when r ranks first, -1 when o
// does, 0 when the transaction ID must decide. An eligible branch first; then the larger T; equal T, the smaller U/G
// (U_r·G_o < U_o·G_r in 128 bits); then the smaller U.
func (r LotteryRank) Compare(o LotteryRank) int {
	if r.Eligible != o.Eligible {
		if r.Eligible {
			return 1
		}
		return -1
	}
	if r.T != o.T {
		return cmpU(r.T, o.T)
	}
	h1, l1 := bits.Mul64(r.U, o.G)
	h2, l2 := bits.Mul64(o.U, r.G)
	if h1 != h2 {
		return -cmpU(h1, h2)
	}
	if l1 != l2 {
		return -cmpU(l1, l2)
	}
	return -cmpU(r.U, o.U)
}

func cmpU(a, b uint64) int {
	switch {
	case a > b:
		return 1
	case a < b:
		return -1
	}
	return 0
}

// BranchDraw is U, the first 8 bytes big-endian of the VRF output of the branch whose stem output is
// given: the draw of the gate and the lottery. Before the lottery starts, branches tied on score are
// ordered by it alone, the smaller first.
func BranchDraw(stem *Output) uint64 {
	return BranchTieBreakDraw(stem)
}

// BranchLotteryRank is the lottery rank of a branch from its own outputs, its capital uncapped: the
// lottery capital recorded in element 0 of its sequencer output's extension tuple, the draw of its stem, and, from the stem,
// the parent's supply (the branch's supply less the slot's inflation) and the gap to the parent. The
// parent's total coverage is not on the branch: it is given, or 0 when unknown, which puts the
// participation below 60% and so treats the branch as eligible, as the ledger did when it admitted it.
func BranchLotteryRank(sigma uint64, seqOut, stemOut *Output, branchSlot uint32, parentTotalCoverage uint64, capital ...uint64) LotteryRank {
	stem, ok := stemOut.StemLock()
	if !ok || stem.TotalSupply < stem.SlotInflation {
		return LotteryRank{}
	}
	x := LotteryCapital(seqOut)
	if len(capital) > 0 {
		x = min(x, capital[0])
	}
	var gap uint32
	if parentSlot := stem.PredecessorOutputID.Slot(); branchSlot > parentSlot+1 {
		gap = branchSlot - parentSlot - 1
	}
	supply := stem.TotalSupply - stem.SlotInflation
	ret := NewLotteryRank(sigma, BranchDraw(stemOut), x, supply, parentTotalCoverage, gap)
	if BranchGateOff && !ret.Eligible {
		// a test ledger without the gate admits every branch, so every branch is eligible
		c1q := LotteryC1q(supply)
		ret.Eligible, ret.T = true, LotteryTerm(sigma, ret.U, ret.G, c1q)
	}
	return ret
}

// LotteryScoreTerm is what a baseline branch of upgrade 9 adds to the score of a milestone built
// on it: its lottery term T, the fixed bonus taken out whether its sequencer output is consumed
// or not (once more when consumed, the counted amount then holding it).
func LotteryScoreTerm(t uint64, consumed bool) uint64 {
	ret := t + TieBreakOffset - BranchBonus
	if consumed {
		ret -= BranchBonus
	}
	return ret
}

// DrawScoreTerm is the score term of a baseline branch of upgrade 9 before the lottery starts:
// σ·(1 − u), the smaller draw first, with the bonus taken out as in LotteryScoreTerm.
func DrawScoreTerm(sigma, u uint64, consumed bool) uint64 {
	hi, _ := bits.Mul64(sigma, ^u)
	return LotteryScoreTerm(hi, consumed)
}

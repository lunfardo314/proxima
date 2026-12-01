package ledger

import (
	"encoding/binary"
	"math"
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

// The lottery of library upgrade 9 (kb/library_upgrade9.md, Annex A): a branch ranks by
// T = sigma x g / (g + E x C1), g the curved lottery capital of the branch, E = -log2(u) its draw.
// Integers only, so that every node ranks branches alike.

// LotteryDraw is E = -log2((U+1) / 2^64) in Q32.32, rounded up by at most a few units: the
// algorithm of Annex A, step by step.
func LotteryDraw(u uint64) uint64 {
	if u == math.MaxUint64 {
		return 0
	}
	v := u + 1
	k := uint64(bits.Len64(v) - 1)
	m := v << (63 - k)
	var frac uint64
	for i := 0; i < 32; i++ {
		hi, lo := bits.Mul64(m, m)
		// s = m*m >> 63, at most 65 bits: the 65th bit is hi's bit 63
		sHi, s := hi>>63, hi<<1|lo>>63
		frac <<= 1
		if sHi != 0 {
			frac |= 1
			m = 1<<63 | s>>1
		} else {
			m = s
		}
	}
	return 64<<32 - (k<<32 | frac)
}

// LotteryTerm is T = sigma x g x 2^32 / (g x 2^32 + E x C1), 0 when g is 0. Exact, the products
// in arbitrary precision; T is at most sigma.
func LotteryTerm(sigma, g, e, c1 uint64) uint64 {
	if g == 0 {
		return 0
	}
	gq := new(big.Int).Lsh(new(big.Int).SetUint64(g), 32)
	num := new(big.Int).Mul(new(big.Int).SetUint64(sigma), gq)
	den := new(big.Int).Add(gq, new(big.Int).Mul(new(big.Int).SetUint64(e), new(big.Int).SetUint64(c1)))
	return num.Quo(num, den).Uint64()
}

// LotteryRank is a branch's place in the lottery: its term, draw and curved capital.
type LotteryRank struct {
	T, E, G uint64
}

// NewLotteryRank is the rank of a branch with lottery capital x, VRF draw u (BranchTieBreakDraw)
// and C1 of its parent's supply.
func NewLotteryRank(sigma, x, u, c1 uint64) LotteryRank {
	g := txbuildercore.LotteryCurve(x, c1)
	e := LotteryDraw(u)
	return LotteryRank{T: LotteryTerm(sigma, g, e, c1), E: e, G: g}
}

// Compare orders two lottery ranks: +1 when r ranks first, -1 when o does, 0 when the two are
// equal and the transaction ID must decide. The larger T first; equal T, the smaller E/g
// (E_r x g_o < E_o x g_r in 128 bits); then the smaller E.
func (r LotteryRank) Compare(o LotteryRank) int {
	if r.T != o.T {
		return cmpU(r.T, o.T)
	}
	h1, l1 := bits.Mul64(r.E, o.G)
	h2, l2 := bits.Mul64(o.E, r.G)
	if h1 != h2 {
		return -cmpU(h1, h2)
	}
	if l1 != l2 {
		return -cmpU(l1, l2)
	}
	return -cmpU(r.E, o.E)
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

// BranchLotteryRank is the lottery rank of a branch from its own sequencer and stem outputs: the
// lottery capital the ledger recorded on the sequencer output, the draw of its VRF output, and
// C1 of the parent's supply (the branch's supply less the slot's inflation).
func BranchLotteryRank(sigma uint64, seqOut, stemOut *Output) LotteryRank {
	var c1 uint64
	if stem, ok := stemOut.StemLock(); ok && stem.TotalSupply >= stem.SlotInflation {
		c1 = txbuildercore.LotteryC1(stem.TotalSupply - stem.SlotInflation)
	}
	return NewLotteryRank(sigma, LotteryCapital(seqOut), BranchTieBreakDraw(stemOut), c1)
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

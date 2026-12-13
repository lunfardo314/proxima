package txbuildercore

import "math/bits"

// The curve of the lottery of library upgrade 9 (kb/library_upgrade9.md, Annex A), shared by the
// node, which ranks branches with it, and the wallet, which rates delegation targets by it.

// LotteryRangeDivisor is k of C1 = S / k, the lower end of the efficient range of capital.
const LotteryRangeDivisor = 110

// LotteryC1 is C1 for the supply on the parent branch's stem.
func LotteryC1(supply uint64) uint64 {
	return supply / LotteryRangeDivisor
}

// LotteryCurve is g(x) with kappa = 1/2: below C1 the capital weighs less than itself, between
// C1 and C2 = 2 x C1 it weighs exactly itself, above C2 half of what exceeds C2 is lost.
func LotteryCurve(x, c1 uint64) uint64 {
	c2 := 2 * c1
	switch {
	case c1 == 0:
		return 0
	case x <= c1:
		// (x*C1 + x*x) / (2*C1) in 128 bits
		h1, l1 := bits.Mul64(x, c1)
		h2, l2 := bits.Mul64(x, x)
		lo, carry := bits.Add64(l1, l2, 0)
		hi := h1 + h2 + carry
		q, _ := bits.Div64(hi, lo, 2*c1)
		return q
	case x <= c2:
		return x
	default:
		return x/2 + c2/2 + (x%2+c2%2)/2
	}
}

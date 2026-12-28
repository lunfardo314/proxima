package ledger

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The test vectors of Annex A of kb/library_upgrade9.md, produced by an independent reference
// implementation with exact integer arithmetic: every node and the ledger must compute these bits.

const vectorSupply uint64 = 99_484_886_000_000 // C1 = 904,408,054,545 motes, Ĉ1 = 862,510

// The quantized curve and the gate's threshold at a participation of 90% and no gap.
func TestLotteryGateVectors(t *testing.T) {
	c1q := LotteryC1q(vectorSupply)
	require.EqualValues(t, 862_510, c1q)
	tc := vectorSupply * 18 / 10
	for _, c := range []struct{ x, g, theta uint64 }{
		{0, 0, 0},
		{10_000_000_000, 4_820, 13_125},
		{20_000_000_000, 9_747, 26_543},
		{452_204_027_272, 323_441, 880_803},
		{904_408_054_545, 862_510, 2_348_810},
		{1_808_816_109_090, 1_725_020, 4_697_620},
		{3_617_632_218_180, 2_587_531, 7_046_433},
		{1_000_000_000_000_000, 477_699_668, 1 << 24},
	} {
		require.EqualValues(t, c.g, LotteryGq(c.x, c1q), "x = %d", c.x)
		theta, noGate := BranchGateThreshold(c.x, vectorSupply, tc, 0)
		require.False(t, noGate)
		require.EqualValues(t, c.theta, theta, "x = %d", c.x)
	}
}

// Eligibility at the boundary and the term T; a rank carries T only when eligible.
func TestLotteryTermVectors(t *testing.T) {
	tc := vectorSupply * 18 / 10
	for _, c := range []struct {
		x, u     uint64
		eligible bool
		t        uint64
	}{
		{904_408_054_545, 0x0000000000000000, true, 10_000_000},
		{904_408_054_545, 0x23D709FFFFFFFFFF, true, 8_771_929},
		{904_408_054_545, 0x23D70A0000000000, false, 8_771_929},
		{904_408_054_545, 0x5555555555555555, false, 7_500_000},
		{452_204_027_272, 0x0A3D70A3D70A3D70, true, 9_036_143},
		{20_000_000_000, 0x0067AEFFFFFFFFFF, true, 8_771_941},
		{20_000_000_000, 0x0067AF0000000000, false, 8_771_941},
		{20_000_000_000, 0x0000100000000000, true, 9_999_156},
	} {
		r := NewLotteryRank(10_000_000, c.u, c.x, vectorSupply, tc, 0)
		require.Equal(t, c.eligible, r.Eligible, "x = %d, U = %#016x", c.x, c.u)
		c1q := LotteryC1q(vectorSupply)
		require.EqualValues(t, c.t, LotteryTerm(10_000_000, c.u, LotteryGq(c.x, c1q), c1q), "x = %d, U = %#016x", c.x, c.u)
		// the rank carries the term only for a branch that passes the gate; otherwise 0, so that it
		// wins only by a lead in score
		wantT := c.t
		if !c.eligible {
			wantT = 0
		}
		require.EqualValues(t, wantT, r.T, "x = %d, U = %#016x", c.x, c.u)
	}
}

// Participation below 80% opens the gate, empty slots double it, and it is gone at 60% or after
// four empty slots.
func TestLotteryParticipationAndGapVectors(t *testing.T) {
	const x = 904_408_054_545
	for _, c := range []struct {
		pPercent uint64
		gap      uint32
		theta    uint64
		noGate   bool
	}{
		{90, 0, 2_348_810, false},
		{80, 0, 2_348_810, false},
		{75, 0, 3_131_746, false},
		{70, 0, 4_697_620, false},
		{65, 0, 9_395_240, false},
		{62, 0, 23_488_095, false},
		{60, 0, 0, true},
		{80, 1, 4_697_620, false},
		{80, 2, 9_395_240, false},
		{80, 3, 18_790_480, false},
		{80, 4, 0, true},
	} {
		tc := vectorSupply / 100 * 2 * c.pPercent
		theta, noGate := BranchGateThreshold(x, vectorSupply, tc, c.gap)
		require.Equal(t, c.noGate, noGate, "p = %d%%, gap %d", c.pPercent, c.gap)
		require.EqualValues(t, c.theta, theta, "p = %d%%, gap %d", c.pPercent, c.gap)
	}
}

// Ranks: an eligible branch first; equal T falls to the smaller U/G, then the smaller U.
func TestLotteryRankOrder(t *testing.T) {
	require.Equal(t, 1, LotteryRank{Eligible: true, T: 1}.Compare(LotteryRank{T: 9}))
	require.Equal(t, 1, LotteryRank{Eligible: true, T: 5}.Compare(LotteryRank{Eligible: true, T: 4}))
	require.Equal(t, 1, LotteryRank{T: 5, U: 100, G: 20}.Compare(LotteryRank{T: 5, U: 100, G: 10}), "smaller U/G first")
	require.Equal(t, 1, LotteryRank{U: 3}.Compare(LotteryRank{U: 7}), "weight 0: smaller U first")
	require.Equal(t, 0, LotteryRank{U: 3}.Compare(LotteryRank{U: 3}))
}

// The gate is at full strength from 80% participation on, where its threshold stops moving.
func TestBranchGateFullParticipation(t *testing.T) {
	const quantum = uint64(1) << lotteryQuantumBits
	supply := 5_000_000 * quantum
	edge := supply / 5 * 8
	capital := supply / 1000
	full, _ := BranchGateThreshold(capital, supply, 2*supply, 0)
	for _, c := range []struct {
		totalCoverage uint64
		full, larger  bool
	}{
		{2 * supply, true, false},
		{edge, true, false},
		{edge - quantum, false, false}, // the threshold's growth rounds away this close to the edge
		{supply / 10 * 13, false, true},
	} {
		require.Equal(t, c.full, BranchGateFullParticipation(supply, c.totalCoverage))
		theta, noGate := BranchGateThreshold(capital, supply, c.totalCoverage, 0)
		require.False(t, noGate)
		require.Equal(t, c.larger, theta > full)
	}
}

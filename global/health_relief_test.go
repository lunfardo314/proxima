package global

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/stretchr/testify/require"
)

// TestHealthRelief covers the coordinated relaxation of the healthy-branch threshold: it applies
// to branches inside the configured slot window and to nothing else, so a node judges a branch by
// the same rule wherever health is checked — issue gates, attacher acceptance and LRB selection.
func TestHealthRelief(t *testing.T) {
	ledger.InitWithTestingLedgerData()
	// the window is process-global; leave it as found so it cannot leak into other tests
	t.Cleanup(func() { healthReliefWindow.Store(nil) })

	ledgerFraction := LedgerFractionHealthyBranch(1000)
	require.Equal(t, ledgerFraction, FractionHealthyBranchAt(1000), "no relief configured: the ledger fraction applies everywhere")

	// a relief fraction must be a proper fraction inside a non-empty slot range
	require.Error(t, SetHealthRelief(200, 100, Fraction{Numerator: 4, Denominator: 12}))
	require.Error(t, SetHealthRelief(100, 200, Fraction{Numerator: 4, Denominator: 0}))
	require.Error(t, SetHealthRelief(100, 200, Fraction{Numerator: 12, Denominator: 12}))
	// slots come from config as int64: outside the uint32 slot range they are rejected, not wrapped
	require.Error(t, SetHealthRelief(-1, 200, Fraction{Numerator: 4, Denominator: 12}))
	require.Error(t, SetHealthRelief(100, math.MaxUint32+1, Fraction{Numerator: 4, Denominator: 12}))
	require.NoError(t, SetHealthRelief(0, math.MaxUint32, Fraction{Numerator: 4, Denominator: 12}), "a permanent window is valid")
	require.NoError(t, SetHealthRelief(100, 200, Fraction{Numerator: 4, Denominator: 12}))

	relief := Fraction{Numerator: 4, Denominator: 12}
	require.Equal(t, ledgerFraction, FractionHealthyBranchAt(99), "before the window")
	require.Equal(t, relief, FractionHealthyBranchAt(100), "first slot of the window")
	require.Equal(t, relief, FractionHealthyBranchAt(150))
	require.Equal(t, relief, FractionHealthyBranchAt(200), "last slot of the window")
	require.Equal(t, ledgerFraction, FractionHealthyBranchAt(201), "after the window")

	from, to, fraction, ok := HealthRelief()
	require.True(t, ok)
	require.EqualValues(t, 100, from)
	require.EqualValues(t, 200, to)
	require.Equal(t, relief, fraction)

	// A branch whose verdict differs under the two fractions, to show which one is applied where.
	// Note the direction: the test ledger relaxes its own fraction (0/1, everything healthy), so
	// here the relief fraction is the stricter of the two — in production it is the looser one.
	// What the test pins down is the slot at which each fraction takes over, not their order.
	const supply = uint64(12_000)
	const coverageDelta = uint64(3_000) // 3/12 of supply: below the relief fraction, above the test ledger's
	require.True(t, IsHealthyCoverageDelta(coverageDelta, supply, ledgerFraction))
	require.False(t, IsHealthyCoverageDelta(coverageDelta, supply, relief))

	require.False(t, IsHealthyBranchAt(150, coverageDelta, supply), "inside the window: judged by the relief fraction")
	require.True(t, IsHealthyBranchAt(99, coverageDelta, supply), "before the window: judged by the ledger fraction")
	require.True(t, IsHealthyBranchAt(201, coverageDelta, supply), "after the window: judged by the ledger fraction")
}

// TestIsHealthyCoverageDeltaNoOverflow checks the predicate with products beyond 64 bits: at the
// supply ceiling (1 GPROX = 1e15 motes) a numerator above about 18,000 overflowed the uint64
// cross-multiplication, turning a healthy verdict into an unhealthy one or the reverse.
func TestIsHealthyCoverageDeltaNoOverflow(t *testing.T) {
	const supply = uint64(1_000_000_000_000_000)
	// 1/2 written with large terms: supply*num and delta*den are both far above 2^64
	half := Fraction{Numerator: 1_000_000, Denominator: 2_000_000}
	require.True(t, IsHealthyCoverageDelta(supply/2+1, supply, half))
	require.False(t, IsHealthyCoverageDelta(supply/2, supply, half), "strictly greater")
	require.False(t, IsHealthyCoverageDelta(supply/2-1, supply, half))

	// the largest terms a Fraction can hold, with the largest delta and supply
	maxFrac := Fraction{Numerator: math.MaxInt - 1, Denominator: math.MaxInt}
	require.True(t, IsHealthyCoverageDelta(math.MaxUint64, math.MaxUint64-1, maxFrac))
	require.False(t, IsHealthyCoverageDelta(math.MaxUint64/2, math.MaxUint64, maxFrac))

	// the common case is unchanged
	sevenTwelfths := Fraction{Numerator: 7, Denominator: 12}
	require.True(t, IsHealthyCoverageDelta(7001, 12000, sevenTwelfths))
	require.False(t, IsHealthyCoverageDelta(7000, 12000, sevenTwelfths))
}

// TestNodeInfoHealthRelief checks the wallet-side reading of the window a node publishes: the
// relief fraction inside it, the ledger fraction outside it and on a node without relief.
func TestNodeInfoHealthRelief(t *testing.T) {
	ledgerFraction := Fraction{Numerator: 7, Denominator: 12}
	relief := Fraction{Numerator: 1, Denominator: 2}

	none := &NodeInfo{}
	require.Equal(t, ledgerFraction, none.FractionHealthyBranchAt(150, ledgerFraction))

	ni := &NodeInfo{HealthRelief: &HealthReliefInfo{FromSlot: 100, ToSlot: 200, Numerator: 1, Denominator: 2}}
	require.Equal(t, ledgerFraction, ni.FractionHealthyBranchAt(99, ledgerFraction))
	require.Equal(t, relief, ni.FractionHealthyBranchAt(100, ledgerFraction))
	require.Equal(t, relief, ni.FractionHealthyBranchAt(200, ledgerFraction))
	require.Equal(t, ledgerFraction, ni.FractionHealthyBranchAt(201, ledgerFraction))

	// the window is published under "health_relief" in the node info API, and omitted without one
	var published map[string]any
	require.NoError(t, json.Unmarshal(ni.Bytes(), &published))
	require.Equal(t, map[string]any{"from_slot": 100.0, "to_slot": 200.0, "numerator": 1.0, "denominator": 2.0}, published["health_relief"])
	published = nil
	require.NoError(t, json.Unmarshal(none.Bytes(), &published))
	require.NotContains(t, published, "health_relief")
}

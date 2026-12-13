package factory

import (
	"fmt"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/ledger/base"

	"github.com/stretchr/testify/require"
)

// TestLateBound checks the too-late bound of the late-arrival policy: lateMinTicks for a chain with
// no capital, linear in the chain's capital as a share of the supply, lateMaxTicks from
// 1/lateFullCapitalShare of the supply on, and lateMaxTicks when the supply is unknown.
func TestLateBound(t *testing.T) {
	const supply = 100_000_000
	full := uint64(supply / lateFullCapitalShare)

	require.EqualValues(t, lateMinTicks, lateBound(0, supply))
	require.InDelta(t, float64(lateMinTicks+lateMaxTicks)/2, lateBound(full/2, supply), 1e-9)
	require.EqualValues(t, lateMaxTicks, lateBound(full, supply))
	require.EqualValues(t, lateMaxTicks, lateBound(supply, supply))
	require.EqualValues(t, lateMaxTicks, lateBound(1, 0))

	// monotonic in the capital
	prev := lateBound(0, supply)
	for c := uint64(0); c <= full; c += full / 100 {
		b := lateBound(c, supply)
		require.GreaterOrEqual(t, b, prev)
		prev = b
	}
}

// TestLateLogReport checks the reporting rule of the late-arrival policy's log: a chain late in fewer
// than lateReportMin of the last lateReportSlots slots is not reported, one late in lateReportMin is,
// once per lateReportSlots slots, and slots leaving the window are forgotten.
func TestLateLogReport(t *testing.T) {
	var lines []string
	logf := func(format string, args ...any) { lines = append(lines, fmt.Sprintf(format, args...)) }

	l := newLateLog()
	var id base.ChainID
	id[0] = 1
	c := &lateChain{name: "slow", bySlot: make(map[uint32]lateSlot)}
	l.chains[id] = c

	// late in 3 of the last 10 slots: not reported
	for _, s := range []uint32{100, 103, 106} {
		c.bySlot[s] = lateSlot{ticks: 6, branches: 5}
	}
	l.report(logf, 80*time.Millisecond)
	require.Empty(t, lines)

	// a fourth late slot: reported once, with the worst lateness and the branches summed
	c.bySlot[108] = lateSlot{ticks: 20, branches: 2}
	l.report(logf, 80*time.Millisecond)
	require.Len(t, lines, 1)
	require.Contains(t, lines[0], "(slow) arrived too late in 4 of the last 10 slots, by up to 20 ticks")
	require.Contains(t, lines[0], "passed over 17 branches")

	// still late, but within lateReportSlots of the last report: not reported again
	c.bySlot[109] = lateSlot{ticks: 6, branches: 1}
	l.report(logf, 80*time.Millisecond)
	require.Len(t, lines, 1)

	// ten slots on, slots 100-108 have left the window: two late slots remain, not reported
	c.bySlot[118] = lateSlot{ticks: 6, branches: 1}
	l.report(logf, 80*time.Millisecond)
	require.Len(t, lines, 1)
	require.Len(t, c.bySlot, 2)
}

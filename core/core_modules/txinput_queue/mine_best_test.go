package txinput_queue

import (
	"encoding/binary"
	"testing"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// TestImprovesBestMineTransit covers the gate that lets a transaction-hash transit go
// further only if it ranks before the best one already seen for the same predecessor in the
// canonical order (older slot first, then the smaller MineSolutionKey): a worse or equal one is
// dropped, a better one replaces the best, an older slot always wins, a later slot is a new
// contest only once the best one's slot has passed (so a best transit nobody settles holds the
// gate for its own slot only), and predecessors are kept apart and forgotten after
// mineSolutionSlots.
func TestImprovesBestMineTransit(t *testing.T) {
	q := &TxInputQueue{mineBest: make(map[base.OutputID][]byte)}
	key := func(slot uint32, work uint64) []byte {
		ret := binary.BigEndian.AppendUint32(nil, slot)
		return binary.BigEndian.AppendUint64(ret, work)
	}
	predA := base.MustNewOutputID(base.NewTransactionID(base.T(100, 0), base.TransactionIDShort{1}, false), 0)
	predB := base.MustNewOutputID(base.NewTransactionID(base.T(100, 0), base.TransactionIDShort{2}, false), 0)

	require.True(t, q.improvesBestMineTransit(predA, key(101, 500), 101, 101), "the first transit of a predecessor")
	require.False(t, q.improvesBestMineTransit(predA, key(101, 500), 101, 101), "an equal one is not an improvement")
	require.False(t, q.improvesBestMineTransit(predA, key(101, 900), 101, 101), "a larger work value is worse")
	require.True(t, q.improvesBestMineTransit(predA, key(101, 100), 101, 101), "a smaller work value is better")
	require.False(t, q.improvesBestMineTransit(predA, key(102, 1), 102, 101), "a later slot waits while the contest of the best one runs")
	require.True(t, q.improvesBestMineTransit(predA, key(102, 900), 102, 102), "once its slot has passed, a later slot is a new contest")
	require.False(t, q.improvesBestMineTransit(predA, key(102, 900), 102, 102), "and within it only an improvement passes")
	require.True(t, q.improvesBestMineTransit(predA, key(102, 800), 102, 102))
	require.True(t, q.improvesBestMineTransit(predA, key(101, 1<<40), 101, 102), "an older slot always wins")
	require.True(t, q.improvesBestMineTransit(predB, key(101, 900), 101, 101), "another predecessor has its own best")

	// far later, the old predecessors are forgotten
	later := uint32(101 + mineSolutionSlots + 10)
	predC := base.MustNewOutputID(base.NewTransactionID(base.T(later-1, 0), base.TransactionIDShort{3}, false), 0)
	require.True(t, q.improvesBestMineTransit(predC, key(later, 1), later, later))
	require.NotContains(t, q.mineBest, predA)
	require.NotContains(t, q.mineBest, predB)
}

// TestFutureMineTransitDoesNotStaleEarlierSlots: a transit stamped ahead of the current slot, recorded
// as the best for its predecessor, leaves the gate open to the transits of the slots before it,
// which the canonical order ranks first.
func TestFutureMineTransitDoesNotStaleEarlierSlots(t *testing.T) {
	q := &TxInputQueue{mineBest: make(map[base.OutputID][]byte)}
	key := func(slot uint32, work uint64) []byte {
		ret := binary.BigEndian.AppendUint32(nil, slot)
		return binary.BigEndian.AppendUint64(ret, work)
	}
	const S = uint32(400_000) // the current slot; the predecessor settled in S-1
	pred := base.MustNewOutputID(base.NewTransactionID(base.T(S-1, 86), base.TransactionIDShort{7}, false), 0)

	ahead := S + 5
	require.True(t, q.improvesBestMineTransit(pred, key(ahead, 1<<40), ahead, S))
	for slot := ahead - 1; slot >= S; slot-- {
		require.True(t, q.improvesBestMineTransit(pred, key(slot, 1<<40), slot, S), "a transit of slot %d ranks before it", slot)
	}
	require.False(t, q.improvesBestMineTransit(pred, key(ahead, 0), ahead, S), "and the one ahead no longer passes while slot S runs")
}

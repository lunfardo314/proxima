package workflow

import (
	"path/filepath"
	"testing"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/txstore"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// The purge floor follows only sealed branches the node has committed and never goes down, and the
// purger deletes the day stores lying wholly below it, keeping the one the floor falls in.
func TestTxStorePurger(t *testing.T) {
	env := newWorkflowDummyEnvironment()
	days, err := txstore.OpenBadgerDayStores(filepath.Join(t.TempDir(), "txstores"), "", 0, nil)
	require.NoError(t, err)
	t.Cleanup(days.Close)
	ids := map[uint32]base.TransactionID{}
	for _, slot := range []uint32{100, 9000, 20000} {
		ids[slot] = base.RandomTransactionID(false, 1, base.T(slot, 5))
		_, err := days.PersistTxBytes([]byte{1}, ids[slot])
		require.NoError(t, err)
	}
	w := &Workflow{environment: env, purger: &txStorePurger{
		keepSlots:   5,
		floorGauge:  prometheus.NewGauge(prometheus.GaugeOpts{Name: "test_floor"}),
		slotsPurged: prometheus.NewCounter(prometheus.CounterOpts{Name: "test_purged"}),
	}}
	has := func(slot uint32) bool {
		id := ids[slot]
		return days.HasTxBytes(&id)
	}

	committed := base.RandomTransactionID(true, 0, base.T(9005, 0))
	uncommitted := base.RandomTransactionID(true, 1, base.T(20005, 0))
	olderCommitted := base.RandomTransactionID(true, 2, base.T(8000, 0))
	later := base.RandomTransactionID(true, 3, base.T(17485, 0))
	// any valid root record makes a branch committed; the genesis one serves
	rr := multistate.FetchAnyLatestRootRecord(env.stateStore)
	batch := env.stateStore.BatchedWriter()
	for _, id := range []base.TransactionID{committed, olderCommitted, later} {
		multistate.WriteRootRecord(batch, id, rr)
	}
	require.NoError(t, batch.Commit())

	w.raisePurgeFloor(uncommitted) // not on this node's lineage: ignored
	require.Zero(t, w.purger.floor.Load())
	w.purgeRound(days) // no floor yet: nothing deleted
	require.True(t, has(100))

	w.raisePurgeFloor(committed)
	require.EqualValues(t, 9000, w.purger.floor.Load())
	w.raisePurgeFloor(olderCommitted) // the floor only rises
	require.EqualValues(t, 9000, w.purger.floor.Load())

	// the day of slot 100 lies below 9000 and goes; the day of 9000 holds the floor and stays
	w.purgeRound(days)
	require.False(t, has(100))
	require.True(t, has(9000))
	require.True(t, has(20000))

	// the floor reaches the next day's first slot: that day goes
	w.raisePurgeFloor(later)
	require.EqualValues(t, 17480, w.purger.floor.Load())
	w.purgeRound(days)
	require.False(t, has(9000))
	require.True(t, has(20000))
	oldest, _ := days.OldestSlot()
	require.EqualValues(t, 17480, oldest)
}

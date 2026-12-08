package workflow

import (
	"testing"
	"time"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/txstore"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// The purge floor follows only sealed branches the node has committed and never goes down. The
// purger drops whole slots strictly below it, oldest first, only once a period's worth of slots
// has gathered below the floor, at most maxDropSlots at a time and not twice within
// minDropInterval, and leaves everything from the floor on.
func TestTxStorePurger(t *testing.T) {
	env := newWorkflowDummyEnvironment()
	store := env.txBytesStore.(*txstore.SimpleTxBytesStore)
	const perSlot = 3
	for slot := uint32(100); slot <= 110; slot++ {
		for i := 0; i < perSlot; i++ {
			id := base.RandomTransactionID(false, byte(i), base.T(slot, 5))
			_, err := store.PersistTxBytes([]byte{byte(i)}, id)
			require.NoError(t, err)
		}
	}
	w := &Workflow{environment: env, purger: &txStorePurger{
		keepSlots:    5,
		reclaimSlots: 4,
		floorGauge:   prometheus.NewGauge(prometheus.GaugeOpts{Name: "test_floor"}),
		slotsPurged:  prometheus.NewCounter(prometheus.CounterOpts{Name: "test_purged"}),
	}}
	count := func(slot uint32) (n int) {
		store.Iterator(base.Slot2Bytes(slot)).IterateKeys(func([]byte) bool { n++; return true })
		return
	}

	committed := base.RandomTransactionID(true, 0, base.T(108, 0))
	uncommitted := base.RandomTransactionID(true, 1, base.T(110, 0))
	olderCommitted := base.RandomTransactionID(true, 2, base.T(106, 0))
	later := base.RandomTransactionID(true, 3, base.T(110, 0))
	// any valid root record makes a branch committed; the genesis one serves
	rr := multistate.FetchAnyLatestRootRecord(env.stateStore)
	batch := env.stateStore.BatchedWriter()
	multistate.WriteRootRecord(batch, committed, rr)
	multistate.WriteRootRecord(batch, olderCommitted, rr)
	multistate.WriteRootRecord(batch, later, rr)
	require.NoError(t, batch.Commit())

	w.raisePurgeFloor(uncommitted) // not on this node's lineage: ignored
	require.Zero(t, w.purger.floor.Load())
	w.raisePurgeFloor(committed)
	require.EqualValues(t, 103, w.purger.floor.Load())
	w.raisePurgeFloor(olderCommitted) // the floor only rises
	require.EqualValues(t, 103, w.purger.floor.Load())

	// three slots below the floor, fewer than a period: nothing dropped yet
	w.purgeRound(store)
	require.EqualValues(t, 100, w.purger.next.Load())
	require.Equal(t, perSlot, count(100))

	// the floor moves to 105: a period's worth below it, dropped at once
	w.raisePurgeFloor(later)
	require.EqualValues(t, 105, w.purger.floor.Load())
	w.purgeRound(store)
	require.EqualValues(t, 105, w.purger.next.Load())
	for slot := uint32(100); slot < 105; slot++ {
		require.Zero(t, count(slot), "slot %d still held", slot)
	}
	for slot := uint32(105); slot <= 110; slot++ {
		require.Equal(t, perSlot, count(slot), "slot %d lost transactions", slot)
	}

	// a node far behind drops in steps of maxDropSlots, not twice within minDropInterval
	w.purger.floor.Store(105 + maxDropSlots + 3)
	w.purgeRound(store)
	require.EqualValues(t, 105, w.purger.next.Load(), "dropped again within the interval")
	w.purger.lastDrop = time.Time{}
	w.purgeRound(store)
	require.EqualValues(t, 105+maxDropSlots, w.purger.next.Load())
	w.purger.lastDrop = time.Time{}
	w.purgeRound(store) // 3 left, under a period: they wait
	require.EqualValues(t, 105+maxDropSlots, w.purger.next.Load())
}

package txstore

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/unitrie/adaptors/badger_adaptor"
	"github.com/stretchr/testify/require"
)

// The day stores on Badger: a transaction goes to the legacy store while its slot is within the
// legacy range and to the day store of its slot otherwise, created on the first write and named by
// its range; reads and iteration reach every store, keys in slot order as from one store; a reopen
// finds the same layout; DropBelow deletes whole stores below a slot, directories included.
func TestDayStores(t *testing.T) {
	root := t.TempDir()
	legacyDir, daysDir := filepath.Join(root, "txstore"), filepath.Join(root, "txstores")
	tx := func(slot uint32, i byte) base.TransactionID {
		return base.RandomTransactionID(i == 0, i, base.T(slot, i))
	}

	// the legacy store, as a node of the older layout leaves it
	legacy := badger_adaptor.New(badger_adaptor.MustCreateOrOpenBadgerDB(legacyDir))
	single := NewSimpleTxBytesStore(legacy)
	var legacyIDs []base.TransactionID
	for slot := uint32(100); slot <= 110; slot++ {
		id := tx(slot, 0)
		_, err := single.PersistTxBytes([]byte{1}, id)
		require.NoError(t, err)
		legacyIDs = append(legacyIDs, id)
	}
	require.NoError(t, legacy.Close())

	d, err := OpenBadgerDayStores(daysDir, legacyDir, nil)
	require.NoError(t, err)
	oldest, found := d.OldestSlot()
	require.True(t, found)
	require.EqualValues(t, 100, oldest)

	// slot 105 is within the legacy range, the others go to day stores
	ids := map[uint32]base.TransactionID{105: tx(105, 1), 9000: tx(9000, 1), 9100: tx(9100, 1), 20000: tx(20000, 1)}
	batch := map[base.TransactionID][]byte{}
	for _, id := range ids {
		batch[id] = []byte{2}
	}
	require.NoError(t, d.PersistTxBytesBatch(batch))
	extra := tx(9000, 2)
	_, err = d.PersistTxBytes([]byte{3}, extra)
	require.NoError(t, err)

	dirs := func() []string {
		entries, err := os.ReadDir(daysDir)
		require.NoError(t, err)
		var ret []string
		for _, e := range entries {
			ret = append(ret, e.Name())
		}
		return ret
	}
	require.Equal(t, []string{"0000008740-0000017479", "0000017480-0000026219"}, dirs())

	check := func(d *DayStores) {
		for _, id := range append(legacyIDs, extra) {
			require.True(t, d.HasTxBytes(&id))
		}
		for _, id := range ids {
			require.NotNil(t, d.GetTxBytes(&id))
		}
		var keys [][]byte
		d.Iterator(nil).IterateKeys(func(k []byte) bool {
			keys = append(keys, append([]byte(nil), k...))
			return true
		})
		require.Len(t, keys, len(legacyIDs)+len(ids)+1)
		for i := 1; i < len(keys); i++ {
			require.True(t, bytes.Compare(keys[i-1], keys[i]) < 0, "keys out of order")
		}
		n := 0
		d.Iterator(base.Slot2Bytes(9000)).Iterate(func(k, v []byte) bool { n++; return true })
		require.Equal(t, 2, n)
	}
	check(d)

	// a reopen finds the same layout, the legacy range included
	d.Close()
	d, err = OpenBadgerDayStores(daysDir, legacyDir, nil)
	require.NoError(t, err)
	t.Cleanup(d.Close)
	check(d)

	// the legacy store ends at 110: below 9000 it goes, the day store holding 9000 stays
	gone, err := d.DropBelow(9000)
	require.NoError(t, err)
	require.Equal(t, [][2]uint32{{100, 110}}, gone)
	_, err = os.Stat(legacyDir)
	require.True(t, os.IsNotExist(err), "the legacy store directory is still there")
	require.False(t, d.HasTxBytes(&legacyIDs[0]))
	require.NotNil(t, d.GetTxBytes(&extra))
	oldest, _ = d.OldestSlot()
	require.EqualValues(t, 8740, oldest)

	gone, err = d.DropBelow(17480)
	require.NoError(t, err)
	require.Equal(t, [][2]uint32{{8740, 17479}}, gone)
	require.Equal(t, []string{"0000017480-0000026219"}, dirs())
	require.Nil(t, d.GetTxBytes(&extra))
	id := ids[20000]
	require.NotNil(t, d.GetTxBytes(&id))
}

// A store being deleted while someone still iterates it is closed only once that iteration ends;
// meanwhile the other stores serve reads and writes without waiting.
func TestDayStoresDropWaitsForUsers(t *testing.T) {
	root := t.TempDir()
	d, err := OpenBadgerDayStores(filepath.Join(root, "txstores"), "", nil)
	require.NoError(t, err)
	t.Cleanup(d.Close)
	old := base.RandomTransactionID(false, 1, base.T(100, 1))
	live := base.RandomTransactionID(false, 1, base.T(20000, 1))
	_, err = d.PersistTxBytes([]byte{1}, old)
	require.NoError(t, err)
	_, err = d.PersistTxBytes([]byte{1}, live)
	require.NoError(t, err)

	inside, release := make(chan struct{}), make(chan struct{})
	go d.Iterator(base.Slot2Bytes(100)).IterateKeys(func([]byte) bool {
		close(inside)
		<-release
		return true
	})
	<-inside

	dropped := make(chan struct{})
	go func() {
		_, err := d.DropBelow(8740)
		require.NoError(t, err)
		close(dropped)
	}()

	// the drop waits for the iteration, the other store does not
	start := time.Now()
	require.NotNil(t, d.GetTxBytes(&live))
	_, err = d.PersistTxBytes([]byte{2}, base.RandomTransactionID(false, 2, base.T(20001, 1)))
	require.NoError(t, err)
	require.Less(t, time.Since(start), time.Second)
	select {
	case <-dropped:
		t.Fatal("the store was deleted while still iterated")
	case <-time.After(100 * time.Millisecond):
	}
	require.False(t, d.HasTxBytes(&old), "a deleted store still answers")
	close(release)
	select {
	case <-dropped:
	case <-time.After(5 * time.Second):
		t.Fatal("the drop did not finish after the iteration ended")
	}
}

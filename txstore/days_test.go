package txstore

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/dgraph-io/badger/v4"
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

	d, err := OpenBadgerDayStores(daysDir, legacyDir, 0, nil)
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
	d, err = OpenBadgerDayStores(daysDir, legacyDir, 0, nil)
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
	d, err := OpenBadgerDayStores(filepath.Join(root, "txstores"), "", 0, nil)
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

// A process that exits without closing a Badger store can leave an empty memtable file, and Badger
// then refuses to open the store ("Create a new file"), which stopped a node's start. The day stores
// remove such files before opening, the legacy store included; a closed DayStores refuses writes.
func TestDayStoresEmptyMemtable(t *testing.T) {
	root := t.TempDir()
	legacyDir, daysDir := filepath.Join(root, "txstore"), filepath.Join(root, "txstores")
	id := base.RandomTransactionID(false, 1, base.T(100, 1))
	legacy := badger_adaptor.New(badger_adaptor.MustCreateOrOpenBadgerDB(legacyDir))
	_, err := NewSimpleTxBytesStore(legacy).PersistTxBytes([]byte{1}, id)
	require.NoError(t, err)
	require.NoError(t, legacy.Close())

	// what the crashed process left behind
	empty := filepath.Join(legacyDir, "00002.mem")
	require.NoError(t, os.WriteFile(empty, nil, 0o644))
	_, err = badger.Open(badger.DefaultOptions(legacyDir).WithLogger(nil))
	require.ErrorContains(t, err, "Create a new file", "Badger opens a store with an empty memtable")
	require.NoError(t, os.Truncate(empty, 0)) // the failed open sized the file; empty it again

	d, err := OpenBadgerDayStores(daysDir, legacyDir, 0, nil)
	require.NoError(t, err)
	require.NotNil(t, d.GetTxBytes(&id))

	d.Close()
	require.Nil(t, d.GetTxBytes(&id))
	_, err = d.PersistTxBytes([]byte{2}, base.RandomTransactionID(false, 2, base.T(20000, 1)))
	require.Error(t, err)
}

// An unclean stop can leave the legacy store's memtable nearly full. The legacy store was written with
// Badger's default memtable size, above the day stores' one: replayed into the smaller one it does not
// fit, and Badger ends the process ("Arena too small"). The legacy store opens with the default size.
func TestDayStoresLegacyFullMemtable(t *testing.T) {
	root := t.TempDir()
	liveDir, legacyDir, daysDir := filepath.Join(root, "live"), filepath.Join(root, "txstore"), filepath.Join(root, "txstores")
	// a small value log keeps the copy below small; it does not affect the memtable
	db, err := badger.Open(badger.DefaultOptions(liveDir).WithValueLogFileSize(1 << 20).WithLogger(nil))
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	// about 50 MB: fits the default memtable of 64 MB, not one of 32 MB
	const numTx, batchSize = 50_000, 500
	single := NewSimpleTxBytesStore(badger_adaptor.New(db))
	batch := make(map[base.TransactionID][]byte, batchSize)
	var last base.TransactionID
	for i := 0; i < numTx; i++ {
		last = base.RandomTransactionID(false, 1, base.T(uint32(100+i/batchSize), 1))
		batch[last] = bytes.Repeat([]byte{byte(i)}, 1000)
		if len(batch) == batchSize {
			require.NoError(t, single.PersistTxBytesBatch(batch))
			clear(batch)
		}
	}
	// the files as an unclean stop leaves them: copied while the store is open
	require.NoError(t, os.CopyFS(legacyDir, os.DirFS(liveDir)))

	d, err := OpenBadgerDayStores(daysDir, legacyDir, 0, nil)
	require.NoError(t, err)
	t.Cleanup(d.Close)
	require.NotNil(t, d.GetTxBytes(&last))
	n := 0
	d.Iterator(nil).IterateKeys(func([]byte) bool { n++; return true })
	require.Equal(t, numTx, n)
}

// A legacy store holding one transaction stamped far ahead must not take the node's new writes: its
// last slot is fixed at the first open, capped at the clock, and saved, so later writes go to day
// stores, a reopen with a later clock keeps it, and the legacy store expires on schedule.
func TestDayStoresLegacyAhead(t *testing.T) {
	root := t.TempDir()
	legacyDir, daysDir := filepath.Join(root, "txstore"), filepath.Join(root, "txstores")
	legacy := badger_adaptor.New(badger_adaptor.MustCreateOrOpenBadgerDB(legacyDir))
	single := NewSimpleTxBytesStore(legacy)
	old := base.RandomTransactionID(false, 1, base.T(100, 1))
	ahead := base.RandomTransactionID(false, 1, base.T(900000, 1))
	for _, id := range []base.TransactionID{old, ahead} {
		_, err := single.PersistTxBytes([]byte{1}, id)
		require.NoError(t, err)
	}
	require.NoError(t, legacy.Close())

	d, err := OpenBadgerDayStores(daysDir, legacyDir, 200, nil)
	require.NoError(t, err)
	fresh := base.RandomTransactionID(false, 2, base.T(300, 1))
	_, err = d.PersistTxBytes([]byte{2}, fresh)
	require.NoError(t, err)
	_, err = os.Stat(filepath.Join(daysDir, "0000000000-0000008739"))
	require.NoError(t, err, "the write past the legacy range did not get a day store")
	d.Close()

	// a later clock does not move the legacy range
	d, err = OpenBadgerDayStores(daysDir, legacyDir, 50000, nil)
	require.NoError(t, err)
	t.Cleanup(d.Close)
	require.NotNil(t, d.GetTxBytes(&old))
	require.NotNil(t, d.GetTxBytes(&fresh))
	gone, err := d.DropBelow(201)
	require.NoError(t, err)
	require.Equal(t, [][2]uint32{{100, 200}}, gone)
	_, err = os.Stat(legacyDir)
	require.True(t, os.IsNotExist(err), "the legacy store was not deleted")
	require.NotNil(t, d.GetTxBytes(&fresh))
}

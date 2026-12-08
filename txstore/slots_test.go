package txstore

import (
	"testing"
	"time"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/unitrie/adaptors/badger_adaptor"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

// LatestSlot recovers the highest slot by descending the txid
// key prefix one byte at a time. Backed by a real SimpleTxBytesStore over an
// in-memory KV so the key layout under test is the production one.
func TestLatestAndOldestSlot(t *testing.T) {
	newStore := func(slots ...uint32) *SimpleTxBytesStore {
		st := NewSimpleTxBytesStore(common.NewInMemoryKVStore())
		for i, s := range slots {
			id := base.RandomTransactionID(false, byte(i+1), base.T(s, 5))
			// key must be the raw txid: persist under an explicit id
			_, err := st.PersistTxBytes([]byte{byte(i)}, id)
			require.NoError(t, err)
		}
		return st
	}

	t.Run("empty store", func(t *testing.T) {
		_, found := LatestSlot(newStore())
		require.False(t, found)
		_, found = OldestSlot(newStore())
		require.False(t, found)
	})

	// Values chosen to exercise every byte position of the big-endian slot,
	// including a carry-free high byte and slot 0.
	for _, c := range []struct {
		name  string
		slots []uint32
		want  uint32
		least uint32
	}{
		{"single slot 0", []uint32{0}, 0, 0},
		{"ascending", []uint32{1, 2, 3}, 3, 1},
		{"unordered insert", []uint32{300, 7, 166984, 12}, 166984, 7},
		{"high byte differs", []uint32{0x00FFFFFF, 0x01000000}, 0x01000000, 0x00FFFFFF},
		{"max-ish slot", []uint32{5, 0xFFFFFFF}, 0xFFFFFFF, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, found := LatestSlot(newStore(c.slots...))
			require.True(t, found)
			require.EqualValues(t, c.want, got)
			got, found = OldestSlot(newStore(c.slots...))
			require.True(t, found)
			require.EqualValues(t, c.least, got)
		})
	}
}

// DropSlots on a real Badger store removes exactly the transactions of the slots dropped, and a
// writer storing transactions meanwhile is never refused: Badger refuses writes while a prefix drop
// runs, so they wait for it, and every one of them is stored.
func TestDropSlotsBadger(t *testing.T) {
	db := badger_adaptor.New(badger_adaptor.MustCreateOrOpenBadgerDB(t.TempDir()))
	t.Cleanup(func() { _ = db.Close() })
	st := NewSimpleTxBytesStore(db)
	value := make([]byte, 1000)
	for slot := uint32(10); slot < 210; slot++ {
		for i := 0; i < 25; i++ {
			_, err := st.PersistTxBytes(value, base.RandomTransactionID(i%5 == 0, byte(i), base.T(slot, byte(i%100))))
			require.NoError(t, err)
		}
	}
	count := func(slot uint32) (n int) {
		st.Iterator(base.Slot2Bytes(slot)).IterateKeys(func([]byte) bool { n++; return true })
		return
	}

	// a writer like the node's, single and batched writes, at slots above the dropped range
	stop := make(chan struct{})
	written := make(chan []base.TransactionID)
	go func() {
		var ids []base.TransactionID
		var slowest time.Duration
		for i := 0; ; i++ {
			select {
			case <-stop:
				t.Logf("slowest write while dropping: %v", slowest)
				written <- ids
				return
			default:
			}
			id := base.RandomTransactionID(false, byte(i), base.T(300+uint32(i%50), byte(i%100)))
			start := time.Now()
			if i%2 == 0 {
				_, err := st.PersistTxBytes(value, id)
				require.NoError(t, err)
			} else {
				require.NoError(t, st.PersistTxBytesBatch(map[base.TransactionID][]byte{id: value}))
			}
			slowest = max(slowest, time.Since(start))
			ids = append(ids, id)
		}
	}()
	time.Sleep(20 * time.Millisecond)
	require.NoError(t, st.DropSlots(10, 150))
	time.Sleep(20 * time.Millisecond)
	close(stop)
	ids := <-written

	for slot := uint32(10); slot < 150; slot++ {
		require.Zero(t, count(slot), "slot %d still held", slot)
	}
	for slot := uint32(150); slot < 210; slot++ {
		require.Equal(t, 25, count(slot), "slot %d lost transactions", slot)
	}
	for _, id := range ids {
		require.True(t, st.HasTxBytes(&id), "a write made during the drop is missing")
	}
	require.NoError(t, st.DropSlots(10, 150)) // nothing left there: a no-op
	require.NoError(t, st.DropSlots(5, 5))    // an empty range
}

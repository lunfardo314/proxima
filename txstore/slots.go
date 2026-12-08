package txstore

import (
	"encoding/binary"
	"fmt"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/unitrie/common"
)

// Keys of the txstore are raw txids, and a txid starts with the 4-byte big-endian slot, so key
// order is slot order and a slot is a key prefix. The scans below need neither the state nor the
// library.

// Iterable is a txstore that can be scanned by key prefix; *SimpleTxBytesStore is one.
type Iterable interface {
	Iterator(prefix []byte) common.KVIterator
}

// BranchesInSlot returns the branch transactions stored at slot; the branch flag is in the txid.
func BranchesInSlot(src Iterable, slot uint32) []base.TransactionID {
	var ret []base.TransactionID
	src.Iterator(base.Slot2Bytes(slot)).IterateKeys(func(k []byte) bool {
		if txid, err := base.TransactionIDFromBytes(k); err == nil && txid.IsBranchTransaction() {
			ret = append(ret, txid)
		}
		return true
	})
	return ret
}

// OldestSlot returns the lowest slot present.
func OldestSlot(src Iterable) (uint32, bool) {
	return extremeSlot(src, false)
}

// LatestSlot returns the highest slot present.
func LatestSlot(src Iterable) (uint32, bool) {
	return extremeSlot(src, true)
}

// extremeSlot finds the highest or lowest slot present without relying on the iteration order,
// which a store need not keep: the slot is recovered one byte at a time, at each position the
// largest (or smallest) byte value that still yields a key, at most 4*256 seeks.
func extremeSlot(src Iterable, highest bool) (uint32, bool) {
	prefix := make([]byte, 0, base.SlotByteLength)
	for pos := 0; pos < base.SlotByteLength; pos++ {
		found := false
		for i := 0; i < 256; i++ {
			b := byte(i)
			if highest {
				b = byte(255 - i)
			}
			cand := append(append(make([]byte, 0, len(prefix)+1), prefix...), b)
			if prefixHasKey(src, cand) {
				prefix, found = cand, true
				break
			}
		}
		if !found {
			return 0, false // empty store
		}
	}
	return binary.BigEndian.Uint32(prefix), true
}

// prefixHasKey reports whether any key starts with prefix; it stops at the first, one seek.
func prefixHasKey(src Iterable, prefix []byte) bool {
	found := false
	src.Iterator(prefix).IterateKeys(func([]byte) bool {
		found = true
		return false
	})
	return found
}

// prefixDropper is a store that deletes every key under some prefixes in one step, as Badger's
// DropPrefix does.
type prefixDropper interface {
	DropPrefix(prefixes ...[]byte) error
}

// DropSlots deletes every transaction stored at slots from up to, not including, to. On Badger it
// is one DropPrefix: it rewrites only the tables holding those slots and gives their space back,
// where deleting key by key leaves tombstones that compaction takes very long to reach. Writes wait
// for it on the store's lock. Badger skips a prefix with no live key, so slots already deleted key
// by key are left as they are.
func (s *SimpleTxBytesStore) DropSlots(from, to uint32) error {
	if to <= from {
		return nil
	}
	s.dropMu.Lock()
	defer s.dropMu.Unlock()
	if d, ok := s.s.(prefixDropper); ok {
		prefixes := make([][]byte, 0, to-from)
		for slot := from; slot < to; slot++ {
			prefixes = append(prefixes, base.Slot2Bytes(slot))
		}
		return d.DropPrefix(prefixes...)
	}
	// a store without prefix drop, such as the in-memory one of tests: key by key
	batchable, ok := s.s.(common.BatchedUpdatable)
	if !ok {
		return fmt.Errorf("DropSlots: the store can neither drop prefixes nor write in batches")
	}
	w := batchable.BatchedWriter()
	for slot := from; slot < to; slot++ {
		s.Iterator(base.Slot2Bytes(slot)).IterateKeys(func(k []byte) bool {
			w.Set(k, nil) // an empty value deletes the key
			return true
		})
	}
	return w.Commit()
}

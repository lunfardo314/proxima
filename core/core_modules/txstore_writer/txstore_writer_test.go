package txstore_writer

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/utxodb"
	"github.com/stretchr/testify/require"
)

// closableStore stands in for the transaction store: once closed, any use panics, as the
// database-backed store does after the node has closed its database
type closableStore struct {
	closed atomic.Bool
	used   atomic.Int32
}

func (s *closableStore) check() {
	if s.closed.Load() {
		s.used.Add(1)
		panic("store used after it was closed")
	}
}

func (s *closableStore) GetTxBytes(_ *base.TransactionID) []byte { s.check(); return nil }
func (s *closableStore) HasTxBytes(_ *base.TransactionID) bool   { s.check(); return false }
func (s *closableStore) PersistTxBytes(_ []byte, txid ...base.TransactionID) (base.TransactionID, error) {
	s.check()
	return txid[0], nil
}
func (s *closableStore) PersistTxBytesBatch(_ map[base.TransactionID][]byte) error {
	s.check()
	return nil
}

// slowStore holds every batch write until released, as the txstore does while its purger drops
// slots, and keeps what it was given.
type slowStore struct {
	closableStore
	release chan struct{}
	stored  sync.Map
}

func (s *slowStore) PersistTxBytesBatch(batch map[base.TransactionID][]byte) error {
	<-s.release
	for txid, data := range batch {
		s.stored.Store(txid, data)
	}
	return nil
}

// A store write that waits holds up neither queueing nor lookups: a batch being written is still
// served from the writer, nothing is lost, and shutdown waits for the write before the store is
// closed.
func TestSlowStoreWrite(t *testing.T) {
	privKey := ledger.InitWithTestingLedgerData()
	t.Cleanup(ledger.ResetForTesting)
	u := utxodb.NewUTXODB(privKey, true)
	var txs []*transaction.Transaction
	for i := 0; i < maxBatchSize+1; i++ {
		_, _, addr := u.GenerateAddress(i + 1)
		txBytes, err := u.MakeTransactionFromFaucet(addr)
		require.NoError(t, err)
		tx, err := transaction.Parse(txBytes)
		require.NoError(t, err)
		txs = append(txs, tx)
	}

	glb := global.NewDefault()
	store := &slowStore{release: make(chan struct{})}
	w := New(glb, store)

	// the first maxBatchSize fill a batch, whose write now waits; the last one must not
	done := make(chan struct{})
	go func() {
		for _, tx := range txs {
			w.PersistTxBytesQueued(tx)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("queueing waited for the store write")
	}
	for _, tx := range txs[:maxBatchSize] {
		id := tx.ID()
		w.TakeCachedTx(&id) // attached: out of the cache, still being written
		require.Equal(t, tx.Bytes(), w.GetTxBytes(&id), "a transaction being written is not served")
	}

	close(store.release)
	glb.Stop()
	require.True(t, glb.WaitAllWorkProcessesStop(5*time.Second))
	for _, tx := range txs {
		_, ok := store.stored.Load(tx.ID())
		require.True(t, ok, "a transaction was not stored")
	}
}

// TestNoWriteAfterStop covers the shutdown order: the writer flushes once when the node stops,
// then the store is closed. A transaction queued after that must neither be written nor arm the
// flush timer, which would fire against the closed store and panic.
func TestNoWriteAfterStop(t *testing.T) {
	privKey := ledger.InitWithTestingLedgerData()
	t.Cleanup(ledger.ResetForTesting)
	u := utxodb.NewUTXODB(privKey, true)
	_, _, addr := u.GenerateAddress(1)
	txBytes, err := u.MakeTransactionFromFaucet(addr)
	require.NoError(t, err)
	tx, err := transaction.Parse(txBytes)
	require.NoError(t, err)

	glb := global.NewDefault()
	store := &closableStore{}
	w := New(glb, store)

	glb.Stop()
	require.True(t, glb.WaitAllWorkProcessesStop(5*time.Second))
	store.closed.Store(true)

	// a straggler arriving after the final flush, as the input queue can still deliver one
	w.PersistTxBytesQueued(tx)
	time.Sleep(maxFlushDelay + 300*time.Millisecond)

	require.Zero(t, store.used.Load(), "the closed store was used")
	require.Zero(t, w.PendingCount())
}

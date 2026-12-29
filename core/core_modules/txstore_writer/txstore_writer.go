// Package txstore_writer implements batched asynchronous writes to the transaction store
// and a cache of recently seen pre-parsed transactions.
//
// Write buffer: collects transactions and flushes them as a single batch to BadgerDB.
// This reduces write amplification and compaction pressure under high TPS.
//
// Transaction cache: keeps up to maxCacheSize recently seen *Transaction objects.
// When a dependency is needed during attachment (pull cycle), the cache serves
// the pre-parsed transaction directly, avoiding redundant parsing.
// Pulled transactions are removed from the cache (but not from the write buffer)
// because once attached to the memDAG, other attachers find them there.
// Capacity-based eviction removes oldest entries.
//
// The store write itself runs outside the writer's mutex, one batch at a time: a store write can
// wait for seconds, as under heavy disk load, and the input and attachment paths,
// which take the mutex, must not wait with it. A batch being written stays readable meanwhile.
package txstore_writer

import (
	"sync"
	"time"

	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
)

const (
	Name          = "txStoreWriter"
	maxBatchSize  = 100
	maxFlushDelay = 500 * time.Millisecond
	maxCacheSize  = 1000
)

type (
	environment interface {
		global.NodeGlobal
	}

	TxStoreWriter struct {
		environment
		store global.TxBytesStore

		mu    sync.Mutex
		cache map[base.TransactionID]*transaction.Transaction
		// write buffer: data needed to flush to DB, independent of cache.
		// An entry can be removed from cache (on pull) but must remain
		// in writeBuf until flushed.
		writeBuf []writeBufEntry
		timer    *time.Timer
		// set by the final flush at shutdown: the store is closed after it, so nothing writes since
		stopped bool
		// FIFO order for capacity eviction
		evictOrder []base.TransactionID
		// batches handed to the store and not yet written, readable meanwhile
		inFlight map[base.TransactionID][]byte
		// oracle data queued and not yet written, readable meanwhile
		pendingOracle map[base.TransactionID][]byte
		// one store write at a time; writing counts those not finished, awaited at shutdown
		writeMu sync.Mutex
		writing sync.WaitGroup
	}

	// writeBufEntry is a transaction to write, or, with oracle set and tx nil, the oracle data of a
	// branch (kb/oracle_data.md)
	writeBufEntry struct {
		txid   base.TransactionID
		tx     *transaction.Transaction
		oracle []byte
	}
)

func New(env environment, store global.TxBytesStore) *TxStoreWriter {
	ret := &TxStoreWriter{
		environment: env,
		store:       store,
		cache:       make(map[base.TransactionID]*transaction.Transaction, maxCacheSize),
		writeBuf:    make([]writeBufEntry, 0, maxBatchSize),
		evictOrder:  make([]base.TransactionID, 0, maxCacheSize),
		inFlight:    make(map[base.TransactionID][]byte),

		pendingOracle: make(map[base.TransactionID][]byte),
	}

	env.MarkWorkProcessStarted(Name)
	go func() {
		<-env.Ctx().Done()
		ret.mu.Lock()
		ret.flushLocked()
		ret.stopped = true
		ret.mu.Unlock()
		ret.writing.Wait() // the store is closed once the work processes have stopped
		env.MarkWorkProcessStopped(Name)
		env.Log().Infof("[%s] STOPPED", Name)
	}()

	env.Log().Infof("[%s] STARTED (batch size: %d, flush delay: %v, cache size: %d)",
		Name, maxBatchSize, maxFlushDelay, maxCacheSize)
	return ret
}

// PersistTxBytesQueued adds a pre-parsed transaction to the cache and write buffer.
// The actual DB write happens when the buffer is full or the flush timer fires.
func (w *TxStoreWriter) PersistTxBytesQueued(tx *transaction.Transaction) {
	txid := tx.ID()

	w.mu.Lock()
	defer w.mu.Unlock()

	if w.stopped {
		return // shutting down: peers still hold the transaction
	}
	if _, exists := w.cache[txid]; exists {
		return // already cached
	}
	if _, exists := w.inFlight[txid]; exists {
		return // being written
	}
	if w.store.HasTxBytes(&txid) {
		return // already persisted
	}

	w.evictIfNeededLocked()

	w.cache[txid] = tx
	w.evictOrder = append(w.evictOrder, txid)
	w.writeBuf = append(w.writeBuf, writeBufEntry{
		txid: txid,
		tx:   tx,
	})

	if len(w.writeBuf) >= maxBatchSize {
		w.flushLocked()
		return
	}
	if w.timer == nil {
		w.timer = time.AfterFunc(maxFlushDelay, func() {
			w.flush()
		})
	}
}

// PersistOracleDataQueued queues the oracle data of a branch, written with the next batch. Until
// it is written it is read with GetPendingOracleData.
func (w *TxStoreWriter) PersistOracleDataQueued(branch base.TransactionID, data []byte) {
	w.mu.Lock()
	defer w.mu.Unlock()

	if w.stopped {
		return
	}
	w.pendingOracle[branch] = data
	w.writeBuf = append(w.writeBuf, writeBufEntry{txid: branch, oracle: data})
	if len(w.writeBuf) >= maxBatchSize {
		w.flushLocked()
		return
	}
	if w.timer == nil {
		w.timer = time.AfterFunc(maxFlushDelay, func() {
			w.flush()
		})
	}
}

// GetPendingOracleData returns the oracle data of a branch queued and not yet written, or nil.
func (w *TxStoreWriter) GetPendingOracleData(branch base.TransactionID) []byte {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pendingOracle[branch]
}

// GetCachedTx returns the cached transaction, or nil if not in cache.
// Does NOT remove the entry from cache.
func (w *TxStoreWriter) GetCachedTx(txid *base.TransactionID) *transaction.Transaction {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.cache[*txid]
}

// TakeCachedTx returns the cached transaction and removes the entry from the
// cache. The write buffer is not affected — the transaction will still be
// flushed to DB. Use this when the transaction is about to be attached to the
// memDAG.
func (w *TxStoreWriter) TakeCachedTx(txid *base.TransactionID) *transaction.Transaction {
	w.mu.Lock()
	defer w.mu.Unlock()
	tx, exists := w.cache[*txid]
	if !exists {
		return nil
	}
	delete(w.cache, *txid)
	return tx
}

// HasCached checks if a transaction is in the cache.
func (w *TxStoreWriter) HasCached(txid *base.TransactionID) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, exists := w.cache[*txid]
	return exists
}

// GetTxBytes returns raw bytes of a cached transaction or one being written, or nil.
// Used by pull_tx_server which needs raw bytes to send to peers.
func (w *TxStoreWriter) GetTxBytes(txid *base.TransactionID) []byte {
	w.mu.Lock()
	tx, exists := w.cache[*txid]
	data := w.inFlight[*txid]
	w.mu.Unlock()

	if !exists {
		return data
	}
	return tx.Bytes()
}

// CacheSize returns the number of items currently in the cache.
func (w *TxStoreWriter) CacheSize() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.cache)
}

// PendingCount returns the number of items in the write buffer (not yet flushed to DB).
func (w *TxStoreWriter) PendingCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.writeBuf)
}

// flush acquires the lock and flushes.
func (w *TxStoreWriter) flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stopped {
		return
	}
	w.flushLocked()
}

// flushLocked hands all pending items to the store as one batch, written outside the mutex.
// Caller must hold w.mu.
func (w *TxStoreWriter) flushLocked() {
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if len(w.writeBuf) == 0 {
		return
	}

	batch := make(map[base.TransactionID][]byte, len(w.writeBuf))
	oracleBatch := make(map[base.TransactionID][]byte)
	for _, entry := range w.writeBuf {
		if entry.tx == nil {
			oracleBatch[entry.txid] = entry.oracle
			continue
		}
		batch[entry.txid] = entry.tx.Bytes()
		w.inFlight[entry.txid] = batch[entry.txid]
	}
	w.writeBuf = w.writeBuf[:0]
	w.writing.Add(1)
	go w.write(batch, oracleBatch)
}

// write stores one batch, then takes it out of the in-flight set. Oracle data goes after the
// transactions; nothing needs the two written together.
func (w *TxStoreWriter) write(batch, oracleBatch map[base.TransactionID][]byte) {
	defer w.writing.Done()
	w.writeMu.Lock()
	if len(batch) > 0 {
		w.persist(batch)
	}
	if s, ok := w.store.(global.OracleDataStore); ok && len(oracleBatch) > 0 {
		if err := s.PersistOracleDataBatch(oracleBatch); err != nil {
			w.Log().Errorf("[%s] oracle data write failed (%d branches): %v", Name, len(oracleBatch), err)
		}
	}
	w.writeMu.Unlock()

	w.mu.Lock()
	for txid := range batch {
		delete(w.inFlight, txid)
	}
	for branch := range oracleBatch {
		delete(w.pendingOracle, branch)
	}
	w.mu.Unlock()
}

func (w *TxStoreWriter) persist(batch map[base.TransactionID][]byte) {
	if err := w.store.PersistTxBytesBatch(batch); err != nil {
		w.Log().Errorf("[%s] batch write failed (%d items): %v", Name, len(batch), err)
		for txid, data := range batch {
			key := txid
			_, err2 := w.store.PersistTxBytes(data, key)
			if err2 != nil {
				w.Log().Errorf("[%s] individual write also failed for %s: %v", Name, key.StringShort(), err2)
			}
		}
		return
	}
	w.SetCounter("txstore_batch", len(batch))
}

// evictIfNeededLocked evicts oldest entries when cache is at capacity, and also
// compacts evictOrder by dropping txids no longer in the cache. Caller must hold w.mu.
//
// Compaction is needed because TakeCachedTx removes from `cache` but not from
// `evictOrder`. Under load most cached txs are TakeCachedTx'd quickly, so the
// cache stays below maxCacheSize and the eviction-by-target path below rarely
// runs — without compaction here, evictOrder grows monotonically forever
// (one TransactionID per persisted tx).
func (w *TxStoreWriter) evictIfNeededLocked() {
	// Compact: drop stale txids. This bounds evictOrder at len(cache).
	// Trigger only when slack is significant to avoid O(N) churn on every call.
	if len(w.evictOrder) > 2*len(w.cache) {
		fresh := make([]base.TransactionID, 0, len(w.cache))
		for _, txid := range w.evictOrder {
			if _, exists := w.cache[txid]; exists {
				fresh = append(fresh, txid)
			}
		}
		w.evictOrder = fresh
	}
	if len(w.cache) < maxCacheSize {
		return
	}
	// evict ~10% to avoid frequent eviction
	target := maxCacheSize / 10
	if target < 1 {
		target = 1
	}
	newStart := 0
	evicted := 0
	for i, txid := range w.evictOrder {
		if evicted >= target {
			newStart = i
			break
		}
		if _, exists := w.cache[txid]; !exists {
			// already removed (via TakeCachedTx)
			continue
		}
		delete(w.cache, txid)
		evicted++
		newStart = i + 1
	}
	if newStart > 0 {
		w.evictOrder = w.evictOrder[newStart:]
	}
}

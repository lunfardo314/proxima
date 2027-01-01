package txstore

import (
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"sync"

	"github.com/dgraph-io/badger/v4"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/unitrie/adaptors/badger_adaptor"
	"github.com/lunfardo314/unitrie/common"
)

// DaySlots is the slot range of one day store: the ledger's day, the unit txstore.keep_slots is set in.
// Ranges are aligned to its multiples, so every node draws the same boundaries.
const DaySlots = 8740

// DayStores is a txstore made of one key-value store per day of slots, each in its own directory
// named "<first slot>-<last slot>", plus optionally the single store of the older layout (legacy),
// which takes no slot above the last one it held. A transaction lives in the store of its slot.
// Deleting the history below a slot is closing and removing whole directories: nothing is rewritten
// and no live store waits, unlike deleting inside one store.
type DayStores struct {
	dir     string
	open    StoreOpener
	metrics *storeMetrics

	mu     sync.RWMutex
	legacy *daypart // nil once deleted or when there was none
	parts  []*daypart
	closed bool // no store is opened once closed: a late write fails instead
}

// StoreOpener opens, creating if needed, the key-value store in dir.
type StoreOpener func(dir string) (common.KVStore, func() error, error)

type daypart struct {
	first, last uint32
	dir         string
	store       *SimpleTxBytesStore
	close       func() error
	// users counts those reading or writing the store; a part taken out of the list is closed once
	// it falls to zero, and nobody new can find it
	users sync.WaitGroup
}

// legacyLastFile, in the day stores' directory, holds the legacy store's last slot, fixed when the
// node first opens the day stores.
const legacyLastFile = "legacy_last_slot"

// OpenDayStores opens every day store under dir and, when legacyDir holds a store, that one too.
//
// The legacy store's last slot is fixed at the first open: the latest slot it holds, but not past
// nowSlot. It is never recomputed, since a single transaction stamped ahead of the clock would
// otherwise route every new write to the legacy store and keep it from ever expiring. With nowSlot
// 0 (a tool without a clock) a missing value is computed and not saved.
func OpenDayStores(dir, legacyDir string, nowSlot uint32, open StoreOpener, metrics global.Metrics) (*DayStores, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	ret := &DayStores{dir: dir, open: open}
	if metrics != nil {
		ret.metrics = newStoreMetrics(metrics.MetricsRegistry())
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		var first, last uint32
		if !e.IsDir() {
			continue
		}
		if _, err := fmt.Sscanf(e.Name(), "%d-%d", &first, &last); err != nil || e.Name() != dayDirName(first, last) {
			continue // not a day store
		}
		p, err := ret.openPart(first, last, filepath.Join(dir, e.Name()))
		if err != nil {
			ret.Close()
			return nil, err
		}
		ret.parts = append(ret.parts, p)
	}
	sort.Slice(ret.parts, func(i, j int) bool { return ret.parts[i].first < ret.parts[j].first })

	if legacyDir != "" {
		if _, err := os.Stat(legacyDir); err == nil {
			p, err := ret.openPart(0, 0, legacyDir)
			if err != nil {
				ret.Close()
				return nil, err
			}
			last, err := legacyLast(dir, p.store, nowSlot)
			if err != nil {
				_ = p.close()
				ret.Close()
				return nil, err
			}
			if first, found := OldestSlot(p.store); found && first <= last {
				p.first, p.last = first, last
				ret.legacy = p
			} else {
				_ = p.close() // nothing in its range: nothing to keep
			}
		}
	}
	return ret, nil
}

// legacyLast returns the legacy store's last slot: the saved one, or else its latest slot capped at
// nowSlot, saved when nowSlot is known.
func legacyLast(dir string, legacy *SimpleTxBytesStore, nowSlot uint32) (uint32, error) {
	file := filepath.Join(dir, legacyLastFile)
	if data, err := os.ReadFile(file); err == nil {
		if len(data) != 4 {
			return 0, fmt.Errorf("%s: wrong length %d", file, len(data))
		}
		return binary.BigEndian.Uint32(data), nil
	} else if !os.IsNotExist(err) {
		return 0, err
	}
	last, _ := LatestSlot(legacy)
	if nowSlot == 0 {
		return last, nil
	}
	last = min(last, nowSlot)
	return last, os.WriteFile(file, binary.BigEndian.AppendUint32(nil, last), 0o644)
}

func dayDirName(first, last uint32) string {
	return fmt.Sprintf("%010d-%010d", first, last)
}

func (d *DayStores) openPart(first, last uint32, dir string) (*daypart, error) {
	kv, closeFun, err := d.open(dir)
	if err != nil {
		return nil, fmt.Errorf("opening txstore %s: %w", dir, err)
	}
	return &daypart{first: first, last: last, dir: dir, store: newSharedMetricsStore(kv, d.metrics), close: closeFun}, nil
}

// partFor returns the store holding slot with its user count raised, or nil. Release it with
// users.Done.
func (d *DayStores) partFor(slot uint32) *daypart {
	d.mu.RLock()
	defer d.mu.RUnlock()
	p := d.findLocked(slot)
	if p != nil {
		p.users.Add(1)
	}
	return p
}

func (d *DayStores) findLocked(slot uint32) *daypart {
	if d.legacy != nil && slot <= d.legacy.last {
		return d.legacy
	}
	i := sort.Search(len(d.parts), func(i int) bool { return d.parts[i].last >= slot })
	if i < len(d.parts) && d.parts[i].first <= slot {
		return d.parts[i]
	}
	return nil
}

// partForWrite is partFor, creating the day store of slot when there is none.
func (d *DayStores) partForWrite(slot uint32) (*daypart, error) {
	if p := d.partFor(slot); p != nil {
		return p, nil
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, fmt.Errorf("txstore is closed")
	}
	if p := d.findLocked(slot); p != nil {
		p.users.Add(1)
		return p, nil
	}
	first := slot / DaySlots * DaySlots
	last := first + DaySlots - 1
	p, err := d.openPart(first, last, filepath.Join(d.dir, dayDirName(first, last)))
	if err != nil {
		return nil, err
	}
	d.parts = append(d.parts, p)
	sort.Slice(d.parts, func(i, j int) bool { return d.parts[i].first < d.parts[j].first })
	p.users.Add(1)
	return p, nil
}

func (d *DayStores) GetTxBytes(txid *base.TransactionID) []byte {
	p := d.partFor(txid.Slot())
	if p == nil {
		return nil
	}
	defer p.users.Done()
	return p.store.GetTxBytes(txid)
}

func (d *DayStores) HasTxBytes(txid *base.TransactionID) bool {
	p := d.partFor(txid.Slot())
	if p == nil {
		return false
	}
	defer p.users.Done()
	return p.store.HasTxBytes(txid)
}

func (d *DayStores) PersistTxBytes(txBytes []byte, txidOpt ...base.TransactionID) (base.TransactionID, error) {
	var txid base.TransactionID
	if len(txidOpt) > 0 {
		txid = txidOpt[0]
	} else {
		var err error
		if txid, err = transaction.IDFromParsedTransactionBytes(txBytes); err != nil {
			return base.TransactionID{}, err
		}
	}
	p, err := d.partForWrite(txid.Slot())
	if err != nil {
		return base.TransactionID{}, err
	}
	defer p.users.Done()
	return p.store.PersistTxBytes(txBytes, txid)
}

// PersistTxBytesBatch splits the batch by store; each store's share is written in one batch.
func (d *DayStores) PersistTxBytesBatch(batch map[base.TransactionID][]byte) error {
	return d.persistSplit(batch, (*SimpleTxBytesStore).PersistTxBytesBatch)
}

// GetOracleData returns the oracle data of a branch from the store of its slot.
func (d *DayStores) GetOracleData(branch *base.TransactionID) []byte {
	p := d.partFor(branch.Slot())
	if p == nil {
		return nil
	}
	defer p.users.Done()
	return p.store.GetOracleData(branch)
}

// PersistOracleDataBatch writes each branch's oracle data to the store of the branch's slot.
func (d *DayStores) PersistOracleDataBatch(batch map[base.TransactionID][]byte) error {
	return d.persistSplit(batch, (*SimpleTxBytesStore).PersistOracleDataBatch)
}

// persistSplit splits a batch keyed by transaction ID by store and writes each share with persist.
func (d *DayStores) persistSplit(batch map[base.TransactionID][]byte, persist func(*SimpleTxBytesStore, map[base.TransactionID][]byte) error) error {
	byPart := make(map[*daypart]map[base.TransactionID][]byte)
	defer func() {
		for p := range byPart {
			p.users.Done()
		}
	}()
	for txid, data := range batch {
		p, err := d.partForWrite(txid.Slot())
		if err != nil {
			return err
		}
		if _, seen := byPart[p]; seen {
			p.users.Done() // counted once per store
		} else {
			byPart[p] = make(map[base.TransactionID][]byte)
		}
		byPart[p][txid] = data
	}
	for p, b := range byPart {
		if err := persist(p.store, b); err != nil {
			return err
		}
	}
	return nil
}

// Iterator iterates the keys under prefix across the stores in slot order, so keys come out in the
// order one store would give. A prefix of a whole slot or longer reaches one store.
func (d *DayStores) Iterator(prefix []byte) common.KVIterator {
	return &daysIterator{d: d, prefix: prefix}
}

type daysIterator struct {
	d      *DayStores
	prefix []byte
}

// parts returns the stores whose slots the prefix can match, users raised.
func (it *daysIterator) parts() []*daypart {
	lo, hi := prefixSlotRange(it.prefix)
	it.d.mu.RLock()
	defer it.d.mu.RUnlock()
	var ret []*daypart
	add := func(p *daypart, first, last uint32) {
		if last >= lo && first <= hi {
			p.users.Add(1)
			ret = append(ret, p)
		}
	}
	if it.d.legacy != nil {
		add(it.d.legacy, 0, it.d.legacy.last)
	}
	for _, p := range it.d.parts {
		add(p, p.first, p.last)
	}
	return ret
}

func (it *daysIterator) Iterate(fun func(k, v []byte) bool) {
	ps := it.parts()
	for i, p := range ps {
		stop := false
		p.store.Iterator(it.prefix).Iterate(func(k, v []byte) bool {
			stop = !fun(k, v)
			return !stop
		})
		p.users.Done()
		if stop {
			for _, rest := range ps[i+1:] {
				rest.users.Done()
			}
			return
		}
	}
}

func (it *daysIterator) IterateKeys(fun func(k []byte) bool) {
	ps := it.parts()
	for i, p := range ps {
		stop := false
		p.store.Iterator(it.prefix).IterateKeys(func(k []byte) bool {
			stop = !fun(k)
			return !stop
		})
		p.users.Done()
		if stop {
			for _, rest := range ps[i+1:] {
				rest.users.Done()
			}
			return
		}
	}
}

// prefixSlotRange is the range of slots whose keys can start with prefix: a key starts with its
// 4-byte big-endian slot.
func prefixSlotRange(prefix []byte) (uint32, uint32) {
	var lo, hi [base.SlotByteLength]byte
	for i := 0; i < base.SlotByteLength; i++ {
		if i < len(prefix) {
			lo[i], hi[i] = prefix[i], prefix[i]
		} else {
			lo[i], hi[i] = 0, 0xff
		}
	}
	return binary.BigEndian.Uint32(lo[:]), binary.BigEndian.Uint32(hi[:])
}

// DropBelow closes and deletes every store all of whose slots are below slot. It returns the slot
// ranges deleted. A store still in use is closed once its last user is done.
func (d *DayStores) DropBelow(slot uint32) ([][2]uint32, error) {
	d.mu.Lock()
	var gone []*daypart
	if d.legacy != nil && d.legacy.last < slot {
		gone = append(gone, d.legacy)
		d.legacy = nil
	}
	keep := d.parts[:0]
	for _, p := range d.parts {
		if p.last < slot {
			gone = append(gone, p)
		} else {
			keep = append(keep, p)
		}
	}
	d.parts = keep
	d.mu.Unlock()

	var ret [][2]uint32
	for _, p := range gone {
		p.users.Wait()
		if err := p.close(); err != nil {
			return ret, fmt.Errorf("closing txstore %s: %w", p.dir, err)
		}
		if err := os.RemoveAll(p.dir); err != nil {
			return ret, fmt.Errorf("removing txstore %s: %w", p.dir, err)
		}
		ret = append(ret, [2]uint32{p.first, p.last})
	}
	return ret, nil
}

// OldestSlot is the oldest slot held: the legacy store's oldest while it is there, otherwise the
// first slot of the oldest day store, which can be below its oldest transaction.
func (d *DayStores) OldestSlot() (uint32, bool) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	if d.legacy != nil {
		return d.legacy.first, true
	}
	if len(d.parts) == 0 {
		return 0, false
	}
	return d.parts[0].first, true
}

// Close closes every store, each once its current readers and writers are done. Later reads find
// nothing and later writes fail.
func (d *DayStores) Close() {
	d.mu.Lock()
	all := d.parts
	if d.legacy != nil {
		all = append([]*daypart{d.legacy}, all...)
	}
	d.legacy, d.parts, d.closed = nil, nil, true
	d.mu.Unlock()
	for _, p := range all {
		p.users.Wait()
		_ = p.close()
	}
}

// RemoveEmptyMemtables deletes the empty memtable files of the Badger store in dir. A process that
// exits without closing the store can leave one behind, and Badger then refuses to open the store
// once ("while opening memtables ... Create a new file"). An empty file holds no data.
func RemoveEmptyMemtables(dir string) error {
	files, err := filepath.Glob(filepath.Join(dir, "*.mem"))
	if err != nil {
		return err
	}
	for _, f := range files {
		if fi, err := os.Stat(f); err == nil && fi.Size() == 0 {
			if err := os.Remove(f); err != nil {
				return err
			}
		}
	}
	return nil
}

// UseDayStores tells whether the txstore under daysDir is split into day stores: when the node purges
// it, or when an earlier purging run left the layout behind. Otherwise the single store of the older
// layout is used, as on every node that does not purge.
func UseDayStores(daysDir string, purge bool) bool {
	if purge {
		return true
	}
	_, err := os.Stat(daysDir)
	return err == nil
}

// OpenBadgerDayStores opens the day stores under dir, and the legacy store in legacyDir if any, on
// Badger. Caches and memtables are smaller than a single store's, since several are open at once
// and only the newest takes most writes; transactions stay under the value threshold, so the value
// log stays small. Badger logs to the logger, if given.
func OpenBadgerDayStores(dir, legacyDir string, nowSlot uint32, metrics global.Metrics, logger ...badger.Logger) (*DayStores, error) {
	return OpenDayStores(dir, legacyDir, nowSlot, func(storeDir string) (common.KVStore, func() error, error) {
		if err := RemoveEmptyMemtables(storeDir); err != nil {
			return nil, nil, err
		}
		opts := badger.DefaultOptions(storeDir).WithLogger(nil)
		opts.BlockCacheSize = 32 << 20
		opts.IndexCacheSize = 16 << 20
		opts.MemTableSize = 32 << 20
		opts.ValueLogFileSize = 64 << 20
		opts.NumCompactors = 2
		if storeDir == legacyDir {
			// Badger replays a memtable left by an unclean stop into one of MemTableSize and ends the
			// process if it does not fit ("Arena too small"). The single store ran with the default size.
			opts.MemTableSize = badger.DefaultOptions("").MemTableSize
		}
		if len(logger) > 0 {
			opts.Logger = logger[0]
		}
		db, err := badger.Open(opts)
		if err != nil {
			return nil, nil, err
		}
		return badger_adaptor.New(db), db.Close, nil
	}, metrics)
}

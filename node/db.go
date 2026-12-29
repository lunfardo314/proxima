package node

import (
	"encoding/hex"
	"os"
	"time"

	"github.com/dgraph-io/badger/v4"
	"github.com/lunfardo314/proxima/core/core_modules/txlogger"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/txstore"
	"github.com/lunfardo314/proxima/util/lines"
	"github.com/lunfardo314/unitrie/adaptors/badger_adaptor"
	"github.com/spf13/viper"
)

// initMultiStateLedger opens ledger state DB and initializes global ledger object
func (p *ProximaNode) initMultiStateLedger() {
	var err error
	dbname := global.MultiStateDBName

	// Set cache limits to prevent unbounded memory growth. Otherwise, it leaks memory. Claude Code fix
	opts := badger.DefaultOptions(dbname)
	opts.BlockCacheSize = 64 << 20 // 64MB block cache limit
	opts.IndexCacheSize = 32 << 20 // 32MB index cache limit
	opts.NumCompactors = 2         // reduce from default 4 to lower I/O contention
	opts.Logger = newBadgerLog(p.Log(), dbname)

	if _, err = os.Stat(dbname); err != nil {
		p.Log().Fatalf("can't open '%s': %v", dbname, err) // Badger would create an empty one
	}
	// opened directly: badger_adaptor switches the logger off
	bdb, err := badger.Open(opts)
	if err != nil {
		p.Log().Fatalf("can't open '%s': %v%s", dbname, err, openFilesHint(err))
	}
	p.dbClosedWG.Add(1)
	p.multiStateDB = badger_adaptor.New(bdb)
	p.Log().Infof("opened multi-state DB '%s'", dbname)

	// initialize the ledger library singleton with the ledger ID data from DB
	if err = multistate.InitLedgerFromStore(p.multiStateDB, p.Log().Warnf); err != nil {
		p.Log().Fatalf("can't initialize the ledger: %v", err)
	}
	p.Log().Infof("ledger ID params:\n%s", ledger.L(0).ConstantsLines("       ").String())

	// Log all upgrades in effect
	p.logUpgradesList()

	earliestSlot, earliestBranches := multistate.FetchEarliestBranchIDList(p.multiStateDB)
	p.Log().Infof("current slot: %d", ledger.TimeNow().Slot)
	floor := lines.New()
	for _, id := range earliestBranches {
		floor.Add(id.StringShort())
	}
	p.Log().Infof("earliest retained slot: %d, floor branches: %s", earliestSlot, floor.Join(", "))

	p.RepeatInBackground("Badger_DB_GC_loop", 30*time.Minute, func() bool {
		p.databaseGC()
		return true
	})

	go func() {
		// wait until others will stop
		<-p.workProcessesStopStepChan
		select {
		case <-p.workProcessesStopStepChan:
		case <-time.After(10 * time.Second):
			p.Log().Warnf("forced close of multi-state DB")
		}
		_ = p.multiStateDB.Close()
		p.Log().Infof("multi-state database has been closed")
		p.dbClosedWG.Done()
	}()
}

func (p *ProximaNode) initTxStore() {
	var closeStore func()
	if txstore.UseDayStores(global.TxStoreDaysDirName, viper.GetBool("txstore.purge")) {
		days, err := txstore.OpenBadgerDayStores(global.TxStoreDaysDirName, global.TxStoreDBName, ledger.TimeNow().Slot, p,
			newBadgerLog(p.Log(), global.TxStoreDaysDirName))
		if err != nil {
			p.Log().Fatalf("can't open the transaction store: %v%s", err, openFilesHint(err))
		}
		p.txBytesStore, closeStore = days, days.Close
		oldest, _ := days.OldestSlot()
		p.Log().Infof("opened the transaction store as day stores in '%s', with '%s' while it holds slots; oldest slot %d",
			global.TxStoreDaysDirName, global.TxStoreDBName, oldest)
	} else {
		dbname := global.TxStoreDBName
		// Set cache limits to prevent unbounded memory growth. Otherwise, it leaks memory. Claude Code fix
		opts := badger.DefaultOptions(dbname)
		opts.BlockCacheSize = 64 << 20 // 64MB block cache limit
		opts.IndexCacheSize = 32 << 20 // 32MB index cache limit
		opts.NumCompactors = 2         // reduce from default 4 to lower I/O contention
		opts.Logger = newBadgerLog(p.Log(), dbname)

		if err := txstore.RemoveEmptyMemtables(dbname); err != nil {
			p.Log().Fatalf("can't open the transaction store: %v", err)
		}
		bdb, err := badger.Open(opts)
		if err != nil {
			p.Log().Fatalf("can't open the transaction store: %v%s", err, openFilesHint(err))
		}
		db := badger_adaptor.New(bdb)
		p.txBytesStore, closeStore = txstore.NewSimpleTxBytesStore(db, p), func() { _ = db.Close() }
		p.Log().Infof("opened DB '%s' as transaction store", dbname)
	}
	p.dbClosedWG.Add(1)

	go func() {
		<-p.workProcessesStopStepChan
		select {
		case <-p.workProcessesStopStepChan:
		case <-time.After(10 * time.Second):
			p.Log().Warnf("forced close of transaction store DB")
		}
		closeStore()
		p.Log().Infof("transaction store database has been closed")
		p.dbClosedWG.Done()
	}()
}

func (p *ProximaNode) databaseGC() {
	start := time.Now()
	err := p.multiStateDB.RunValueLogGC(0.5)
	p.Log().Infof("Badger DB GC, took %v, err = '%v'", time.Since(start), err)
	// No value-log GC on the txstore: transactions are smaller than Badger's value threshold, so they
	// live in the LSM tree and the value log holds nothing to reclaim. A purging node gets the space
	// back by deleting whole day stores.
}

// logUpgradesList logs all upgrades with their slots and library hashes.
// Activated upgrades are marked as "IN EFFECT", pending ones as "PENDING".
func (p *ProximaNode) logUpgradesList() {
	slots := ledger.GetAllUpgradeSlots(base.MaxSlot)
	if len(slots) == 0 {
		p.Log().Warnf("no upgrades found in ledger")
		return
	}

	currentSlot := ledger.TimeNow().Slot

	p.Log().Infof("ledger upgrades stored in the database:")
	for _, slot := range slots {
		lib := ledger.L(slot)
		hash := lib.Library.LibraryHash()
		status := "IN EFFECT"
		if slot > currentSlot {
			status = "PENDING"
		}
		p.Log().Infof("       slot %8d: %s  %s", slot, hex.EncodeToString(hash[:]), status)
		if n := lib.FoldedUpgrades(); slot == 0 && n > 0 {
			p.Log().Infof("                      genesis carries library upgrades 1 to %d", n)
		}
		if descr := ledger.UpgradeDescription(slot); descr != "" {
			p.Log().Infof("                      %s", descr)
		}
	}
}

// initTxLogger initializes the transaction logger module.
// The logger starts disabled and can be enabled via API or config.
func (p *ProximaNode) initTxLogger() {
	p.txLogger = txlogger.New(p)
	p.Log().Infof("transaction logger initialized (disabled by default)")

	// Configure TTL if specified
	ttlHours := viper.GetInt("txlogger.ttl_hours")
	if ttlHours > 0 {
		p.txLogger.SetTTL(time.Duration(ttlHours) * time.Hour)
	}

	// Configure on/off API gate
	p.txLogOnOffAPI = viper.GetBool("txlogger.enable_on_off_api")

	// Auto-enable if configured.
	//
	// Diagnostics for the common silent-no-op trap: enable_on_start=true with a
	// missing / unknown / "off" level used to skip silently and leave the logger
	// disabled with no log line. Now: an explicit "off" warns and leaves
	// disabled (the config is internally contradictory); empty / unknown level
	// warns and defaults to "all" (matches the config-template default and the
	// user's evident intent).
	if viper.GetBool("txlogger.enable_on_start") {
		levelStr := viper.GetString("txlogger.level")
		level := parseTxLogLevel(levelStr)
		switch {
		case levelStr == "off":
			p.Log().Warnf(`txlogger: enable_on_start=true but level="off" — contradictory config, leaving disabled`)
		default:
			if level == global.TxLogLevelOff {
				// Empty or unknown string → default to "all".
				if levelStr == "" {
					p.Log().Warnf(`txlogger: enable_on_start=true but level is unset — defaulting to "all"`)
				} else {
					p.Log().Warnf(`txlogger: enable_on_start=true but level=%q is not recognised (valid: off/branch/sequencer/non_sequencer/all) — defaulting to "all"`, levelStr)
				}
				level = global.TxLogLevelAllTransactions
				levelStr = "all"
			}
			p.txLogger.TxLogEnable(level)
			p.Log().Infof("transaction logger auto-enabled with level: %s", levelStr)
		}
	}

	// Close the txlogger DB as part of the COORDINATED shutdown (the same dbClosedWG +
	// workProcessesStopStepChan handshake the multistate and txstore DBs use), not on a
	// fire-and-forget ctx.Done() goroutine. The old goroutine was not awaited by
	// WaitAllDBClosed, so it raced process exit and usually lost: the txlogger badger DB
	// was never closed, its memtable never flushed, and on the next startup badger failed
	// to open the orphaned memtable ("while opening fid: 1 err: Create a new file"),
	// crashing the node in initTxLogger. Registering with dbClosedWG makes WaitAllDBClosed
	// block until the close (and memtable flush) completes. The DB is opened lazily (only
	// when enabled), so guard the close with IsEnabled() but always signal Done().
	p.dbClosedWG.Add(1)
	go func() {
		<-p.workProcessesStopStepChan
		select {
		case <-p.workProcessesStopStepChan:
		case <-time.After(10 * time.Second):
			p.Log().Warnf("forced close of transaction logger DB")
		}
		if p.txLogger.IsEnabled() {
			if err := p.txLogger.Close(); err != nil {
				p.Log().Warnf("error closing transaction logger: %v", err)
			}
			p.Log().Infof("transaction logger closed")
		}
		p.dbClosedWG.Done()
	}()
}

// parseTxLogLevel converts a string level name to TxLogLevel.
func parseTxLogLevel(s string) global.TxLogLevel {
	switch s {
	case "off", "":
		return global.TxLogLevelOff
	case "branch":
		return global.TxLogLevelBranchTransactionsOnly
	case "sequencer":
		return global.TxLogLevelSequencerTransactionsOnly
	case "non_sequencer":
		return global.TxLogLevelNonSequencerTransactionsOnly
	case "all":
		return global.TxLogLevelAllTransactions
	default:
		return global.TxLogLevelOff
	}
}

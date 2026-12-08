package glb

import (
	"os"

	"github.com/dgraph-io/badger/v4"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/txstore"
	"github.com/lunfardo314/unitrie/adaptors/badger_adaptor"
)

var (
	stateDB      *badger.DB
	stateStore   global.Store
	txBytesDB    *badger.DB
	txBytesStore global.TxBytesStore
)

func InitLedgerFromDB() {
	dbName := global.MultiStateDBName
	Infof("Multi-state database: %s", dbName)
	FileMustExist(dbName)
	stateDB = badger_adaptor.MustCreateOrOpenBadgerDB(dbName)
	stateStore = badger_adaptor.New(stateDB)
	AssertNoError(multistate.InitLedgerFromStore(stateStore))
	Infof("ledger was initialized from definitions provided in database '%s'", global.MultiStateDBName)
}

func InitLedgerFromProvidedID() {
	idBytes, err := os.ReadFile(LedgerDefinitionsFileName)
	AssertNoError(err)
	ledger.MustInitLibraryCacheFromJSON(idBytes)
	Infof("ledger was initialized from definitions provided in file '%s'", LedgerDefinitionsFileName)
}

func StateStore() global.Store {
	return stateStore
}

func CloseDatabases() {
	if stateDB != nil {
		_ = stateDB.Close()
	}
	if txBytesDB != nil {
		_ = txBytesDB.Close()
	}
	if days, ok := txBytesStore.(*txstore.DayStores); ok {
		days.Close()
	}
}

// InitTxStoreDB opens the node's transaction store as the node does: the day stores of a purging
// node when they exist, otherwise the single store.
func InitTxStoreDB() {
	if txstore.UseDayStores(global.TxStoreDaysDirName, false) {
		Infof("Transaction store: day stores in %s, with %s while it holds slots", global.TxStoreDaysDirName, global.TxStoreDBName)
		days, err := txstore.OpenBadgerDayStores(global.TxStoreDaysDirName, global.TxStoreDBName, 0, nil)
		AssertNoError(err)
		txBytesStore = days
		return
	}
	txDBName := global.TxStoreDBName
	Infof("Transaction store database: %s", txDBName)

	txBytesDB = badger_adaptor.MustCreateOrOpenBadgerDB(txDBName)
	txBytesStore = txstore.NewSimpleTxBytesStore(badger_adaptor.New(txBytesDB))
}

func TxBytesStore() global.TxBytesStore {
	return txBytesStore
}

// TxBytesDBRaw returns a raw DB adaptor for the txstore, enabling prefix iteration.
func TxBytesDBRaw() *badger_adaptor.DB {
	return badger_adaptor.New(txBytesDB)
}

func InitDBRaw(dbName string) *badger_adaptor.DB {
	Infof("Opening raw database: %s", dbName)
	FileMustExist(dbName)
	stateDB = badger_adaptor.MustCreateOrOpenBadgerDB(dbName)
	return badger_adaptor.New(stateDB)
}

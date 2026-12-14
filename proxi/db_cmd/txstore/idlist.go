package txstore

import (
	"encoding/hex"
	"strconv"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/proxi/glb"
	proxitxstore "github.com/lunfardo314/proxima/txstore"
	"github.com/spf13/cobra"
)

var listAll bool

func initIDListCmd() *cobra.Command {
	idlistCmd := &cobra.Command{
		Use:   "idlist <slot>",
		Short: "lists IDs of transactions in slot from the raw txstore",
		Args:  cobra.MaximumNArgs(1),
		Run:   runIdListCmd,
	}
	idlistCmd.PersistentFlags().BoolVarP(&listAll, "all", "a", false, "list all keys in txstore")
	return idlistCmd
}

func runIdListCmd(_ *cobra.Command, args []string) {
	glb.InitTxStoreDB()
	defer glb.CloseDatabases()
	db, ok := glb.TxBytesStore().(proxitxstore.Iterable)
	glb.Assertf(ok, "txstore does not support prefix iteration")

	var txid base.TransactionID
	count := 0

	var prefix []byte
	var sint int
	var slot uint32
	var err error

	if !listAll {
		glb.Assertf(len(args) == 1, "wrong number of arguments")
		sint, err = strconv.Atoi(args[0])
		glb.AssertNoError(err)
		glb.Assertf(sint <= base.MaxSlot, "wrong slot number")
		slot = uint32(sint)
		prefix = base.Slot2Bytes(slot)
		glb.Infof("slot = %d, hex: %s", slot, hex.EncodeToString(prefix))
	}

	db.Iterator(prefix).IterateKeys(func(k []byte) bool {
		if txid, err = base.TransactionIDFromBytes(k); err != nil {
			return true // not a transaction: the oracle data of a branch
		}
		glb.Infof("%s    hex = %s", txid.String(), txid.StringHex())
		count++
		return true
	})

	glb.Infof("total: %d transactions", count)
}

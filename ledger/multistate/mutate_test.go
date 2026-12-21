package multistate

import (
	"strings"
	"testing"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/util/set256"
	"github.com/stretchr/testify/require"
)

// Lines renders the mutations of a rejected branch into the log, so it must not panic whatever the
// set holds. Chain and transaction deletions share a sort group in which they are ordered by time,
// and a chain deletion has no time of its own: it goes last.
func TestMutationsLinesWithChainDeletions(t *testing.T) {
	txid := func(slot uint32) base.TransactionID {
		return base.NewTransactionID(base.T(slot, base.MaxTickValue), base.TransactionIDShort{1}, false)
	}
	t.Run("several chain deletions", func(t *testing.T) {
		muts := NewMutations()
		for i := 0; i < 5; i++ {
			muts.InsertDelChainMutation(base.RandomChainID())
		}
		var s string
		require.NotPanics(t, func() { s = muts.Sort().Lines("  ").String() })
		require.Equal(t, 5, strings.Count(s, "DELCH"))
	})
	t.Run("mixed with the other mutations", func(t *testing.T) {
		muts := NewMutations()
		muts.InsertDelChainMutation(base.RandomChainID())
		muts.DeleteTxIDs(txid(7), txid(base.MaxSlot-1))
		muts.InsertDelChainMutation(base.RandomChainID())
		muts.DeleteTxIDs(txid(3))
		muts.InsertAddTxMutation(txid(8), set256.Set256{})
		muts.InsertDelOutputMutation(base.MustNewOutputID(txid(5), 0))

		var lns []string
		require.NotPanics(t, func() { lns = strings.Split(strings.TrimSpace(muts.Lines().String()), "\n") })
		var kinds []string
		for _, l := range lns {
			kinds = append(kinds, strings.Fields(l)[0])
		}
		require.Equal(t, []string{"DEL", "ADDTX", "DELTX", "DELTX", "DELTX", "DELCH", "DELCH"}, kinds)
		short := func(slot uint32) string { id := txid(slot); return id.StringShort() }
		require.Contains(t, lns[2], short(3))
		require.Contains(t, lns[3], short(7))
	})
}

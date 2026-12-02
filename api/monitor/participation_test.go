package monitor

import (
	"testing"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/utxodb"
	"github.com/lunfardo314/proxima/txstore"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

// TestParticipatedSlots builds one chain with transitions in a chosen pattern of
// slots, two of them sharing a slot and with gaps between the others, persists
// the transitions in a txstore and checks that the back-walk counts each slot
// of the window holding an output once, leaves out the slot at the window's end,
// and reports an incomplete walk when the txstore does not reach the window start.
func TestParticipatedSlots(t *testing.T) {
	u := utxodb.NewUTXODB(genesisPrivateKey, true)
	privKeys, _, addrs := u.GenerateAddressesWithFaucetAmount(1, 1, 100_000_000_000)
	outs, err := u.SugaredStateReader().GetOutputsForAccount(addrs[0].ControllerID())
	require.NoError(t, err)
	ts := outs[0].ID.Timestamp().AddSlots(1)
	if ts.IsSlotBoundary() {
		ts = ts.AddTicks(10)
	}
	chain, err := u.CreateChainOrigin(privKeys[0], ts)
	require.NoError(t, err)
	s0 := chain.ID.Slot()

	store := txstore.NewSimpleTxBytesStore(common.NewInMemoryKVStore())
	// slot offsets from the origin, one transition each; offset 1 twice
	offsets := []uint32{1, 1, 3, 4, 8}
	for i, off := range offsets {
		succTs := base.T(s0+off, 10)
		if i > 0 && offsets[i-1] == off {
			succTs = chain.ID.Timestamp().AddTicks(int(ledger.L(s0).TransactionPace))
		}
		txBytes, _, _, err := utxodb.MakeChainSuccessorTransaction(&utxodb.MakeChainSuccTransactionParams{
			ChainInput: chain,
			Timestamp:  succTs,
			PrivateKey: privKeys[0],
		})
		require.NoError(t, err)
		_, err = store.PersistTxBytes(txBytes)
		require.NoError(t, err)
		o, err := transaction.OutputWithIDFromTransactionBytes(txBytes, 0)
		require.NoError(t, err)
		cd, ok := ledger.ExtractChainData(o.Output, o.ID)
		require.True(t, ok)
		chain = &ledger.OutputWithChainID{OutputWithID: *o, ChainConstraintData: cd}
	}
	tip := chain.ID
	require.EqualValues(t, s0+8, tip.Slot())

	// window [s0+1, s0+8): slots 1, 3 and 4 hold outputs, slot 8 is the window's end
	n, complete := participatedSlots(store, tip, s0+1, s0+8)
	require.True(t, complete)
	require.Equal(t, 3, n)

	// window [s0+2, s0+9): slots 3, 4 and 8
	n, complete = participatedSlots(store, tip, s0+2, s0+9)
	require.True(t, complete)
	require.Equal(t, 3, n)

	// the origin's transaction is not in the store: a window reaching the origin
	// slot cannot be walked to its start
	_, complete = participatedSlots(store, tip, s0, s0+9)
	require.False(t, complete)
}

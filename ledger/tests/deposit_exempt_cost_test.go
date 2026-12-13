package tests

import (
	"crypto/rand"
	"testing"

	"github.com/lunfardo314/proxima/examples/exhelp"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/utxodb"
	"github.com/stretchr/testify/require"
)

// TestDepositExemptOutputCost checks the attachment cost of outputs that pay no storage deposit: from
// DepositExemptOutputCostFromSlot a tag-along or sendWithDeadline output costs DepositExemptOutputCost,
// every other input and output 1; before that slot everything costs 1. A transaction with enough
// tag-alongs no longer fits the attachment budget, so no milestone can bring it into the state.
func TestDepositExemptOutputCost(t *testing.T) {
	u := utxodb.NewUTXODB(genesisPrivateKey, true)
	keys, _, addrs := u.GenerateAddresses(0, 1)
	key, addr := keys[0], addrs[0]
	require.NoError(t, u.TokensFromFaucet(addr, 1_000*base.PROX))
	withUpgrade7(t, u)
	outs, err := u.SugaredStateReader().GetOutputsForAccount(addr.ControllerID())
	require.NoError(t, err)
	src := outs[0]
	txSlot := uint32(u7Slot + 5)

	var target base.ChainID
	_, _ = rand.Read(target[:])
	tagAlong := &ledger.TagAlongLock{SenderID: base.HolderID(addr), TargetSequencerID: target}

	// validTx builds and validates a transfer of src into numTagAlongs tag-alongs of 1 mote and the remainder
	validTx := func(numTagAlongs int) *transaction.Transaction {
		txb := exhelp.New()
		_, err := txb.ConsumeOutput(src.Output, src.ID)
		require.NoError(t, err)
		txb.PutSignatureUnlock(0)
		for i := 0; i < numTagAlongs; i++ {
			_, err = txb.ProduceOutput(ledger.NewOutput(func(o *ledger.OutputBuilder) {
				o.WithTokenBalance(1).WithLock(tagAlong)
			}))
			require.NoError(t, err)
		}
		_, err = txb.ProduceOutput(ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithTokenBalance(src.Output.TokenBalance() - uint64(numTagAlongs)).WithLock(addr)
		}))
		require.NoError(t, err)
		txb.SetTimestamp(base.T(txSlot, 40))
		txb.ComputeInputCommitment()
		txb.SignED25519(key)
		tx, err := transaction.ParseAndValidate(txb.Bytes(), txb.LoadInputBytes)
		require.NoError(t, err, "every case is valid in the ledger")
		return tx
	}
	// costAt is the cost of tx with the weighting activated at fromSlot
	costAt := func(tx *transaction.Transaction, fromSlot uint32) int {
		saved := transaction.DepositExemptOutputCostFromSlot
		transaction.DepositExemptOutputCostFromSlot = fromSlot
		defer func() { transaction.DepositExemptOutputCostFromSlot = saved }()
		return tx.AttachmentCost()
	}
	w := transaction.DepositExemptOutputCost

	plain := validTx(0)
	require.Equal(t, 2, costAt(plain, txSlot), "no deposit-exempt output: 1 input + 1 output")

	one := validTx(1)
	require.Equal(t, 3, costAt(one, txSlot+1), "before the slot every output costs 1")
	require.Equal(t, 2+w, costAt(one, txSlot), "from the slot the tag-along costs DepositExemptOutputCost")

	budget := ledger.L(txSlot).AttachmentCostBudget
	many := validTx(budget/w + 1)
	require.LessOrEqual(t, costAt(many, txSlot+1), budget, "fits the budget before the slot")
	require.Greater(t, costAt(many, txSlot), budget, "exceeds the budget from the slot")
}

package tests

// From library upgrade 9 the receipt returnToSender demands has exactly four elements, the layout
// the master spends with its key alone. Runs under the library of this package, every upgrade
// folded.

import (
	"testing"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/proxima/examples/exhelp"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/util/testutil"
	"github.com/stretchr/testify/require"
)

func TestUpgrade9ReturnToSenderReceiptPinned(t *testing.T) {
	const slot = uint32(300)
	const swdAmount = 1_000 * base.PROX
	const returnAmount = 200 * base.PROX
	privMaster := testutil.GetTestingPrivateKey(910)
	privTarget := testutil.GetTestingPrivateKey(911)
	addrMaster := ledger.SigLockFromED25519PrivateKey(privMaster)
	addrTarget := ledger.SigLockFromED25519PrivateKey(privTarget)
	lib := ledger.L(slot)

	rtsBin, err := ledger.ReturnToSenderBytecode(returnAmount)
	require.NoError(t, err)
	swd := ledger.NewOutput(func(o *ledger.OutputBuilder) {
		o.WithTokenBalance(swdAmount).WithLock(&ledger.SendWithDeadlineLock{
			MasterID:        base.HolderID(addrMaster),
			TargetID:        base.HolderID(addrTarget),
			TargetType:      ledger.SendWithDeadlineTargetSigLock,
			AcceptanceSlots: 60,
			CleanupSlots:    1100,
		})
		o.PutConstraint(rtsBin, 3)
	})
	swdIn := &ledger.OutputWithID{ID: base.MustNewOutputID(base.RandomTransactionID(false, 0, base.T(slot-5, 10)), 0), Output: swd}

	// an extra element
	_, _, extra, err := lib.CompileExpression("selfIsProducedOutput")
	require.NoError(t, err)

	receipt := func(extra []byte) *ledger.Output {
		return ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithTokenBalance(returnAmount).WithLock(addrMaster)
			o.MustPushConstraint(easyfl.InlineDataBytecode([]byte{0})) // literal: the SWD's input index
			if extra != nil {
				o.MustPushConstraint(extra)
			}
		})
	}
	accept := func(rcpt *ledger.Output) (*transaction.Transaction, error) {
		b := exhelp.New()
		b.SetTimestamp(base.T(slot, 20))
		_, err := b.ConsumeOutput(swdIn.Output, swdIn.ID)
		require.NoError(t, err)
		b.PutUnlockParams(0, 3, []byte{0}) // returnToSender: the receipt is output 0
		b.TxBuilder.ProduceOutput(rcpt.Bytes())
		b.TxBuilder.ProduceOutput(ledger.OutputBasic(int64(swdAmount-returnAmount), addrTarget).Bytes())
		b.ComputeInputCommitment()
		b.SignED25519(privTarget)
		return transaction.ParseAndValidate(b.Bytes(), b.LoadInputBytes)
	}
	spendReceipt := func(tx *transaction.Transaction) error {
		rcptOut, err := tx.ProducedOutputAt(0)
		require.NoError(t, err)
		b := exhelp.New()
		b.SetTimestamp(base.T(slot+1, 20))
		_, err = b.ConsumeOutput(rcptOut, base.MustNewOutputID(tx.ID(), 0))
		require.NoError(t, err)
		b.PutSignatureUnlock(0)
		b.TxBuilder.ProduceOutput(ledger.OutputBasic(int64(returnAmount), addrMaster).Bytes())
		b.ComputeInputCommitment()
		b.SignED25519(privMaster)
		_, err = transaction.ParseAndValidate(b.Bytes(), b.LoadInputBytes)
		return err
	}

	// honest receipt: accepted, and the master can spend it
	tx, err := accept(receipt(nil))
	require.NoError(t, err)
	require.NoError(t, spendReceipt(tx))

	// a receipt with an extra element is refused
	_, err = accept(receipt(extra))
	require.ErrorContains(t, err, "receipt must have exactly 4 elements")
}

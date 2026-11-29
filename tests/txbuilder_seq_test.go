package tests

import (
	"crypto/ed25519"
	"fmt"
	"testing"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/proxima/examples/exhelp"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/utxodb"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/set"
	"github.com/lunfardo314/proxima/util/testutil"
	"github.com/lunfardo314/proxima/util/testutil/txbtest"
	"github.com/stretchr/testify/require"
)

// initializes ledger.Library singleton for all tests and creates testing genesis private key

//var genesisPrivateKey ed25519.PrivateKey

//func init() {
//	genesisPrivateKey = ledger.InitWithTestingLedgerData()
//}

func TestBase(t *testing.T) {
	privKey := testutil.GetTestingPrivateKey()
	addr := ledger.SigLockFromED25519PrivateKey(privKey)
	seqID := base.RandomChainID()
	bal := uint64(1_000_000_000_000)

	sd := seqdata.New().
		SetName("test_seq").
		SetMinimumFee(1)

	predTs := base.T(1000, 50)
	predID := base.MustNewOutputID(base.RandomTransactionID(true, 2, predTs), 0)

	newPredChain := func(frozen ...int64) *ledger.OutputWithChainID {
		// balance, no inflation, then the frozen-coverage bound cell NewAmounts
		// derives, and one value per frozen epoch
		amounts := append([]int64{int64(bal), 0, 0}, frozen...)

		predChain := ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithAmounts(amounts...).WithLock(addr)
			o.PutConstraint(ledger.NewChainConstraint(seqID, 0, 1000, 0, 0, 1, 0).Bytes(), ledger.ConstraintIndexChain)
			_ = o.MustPushConstraint(ledger.NewSequencerConstraint(0).Bytes())
			_ = o.MustPushConstraint(easyfl.InlineDataBytecode(sd.Bytes()))
		})

		pred, ok := ledger.AsOutputWithChainID(predChain, predID)
		require.True(t, ok)
		return &pred
	}

	newTxb := func(ts base.LedgerTime, frozen ...int64) *txbuilder_seq.SeqTxBuilder {
		txb, err := txbuilder_seq.New(txbuilder_seq.Params{
			Timestamp:     ts,
			Predecessor:   newPredChain(frozen...),
			Stem:          nil,
			SignatureType: base.SignatureTypeED25519,
			PrivateKey:    privKey,
			PublicKey:     privKey.Public().(ed25519.PublicKey),
			StateReader:   multistate.DummyStateReader,
		})
		require.NoError(t, err)
		rndEndorsement := base.RandomTransactionID(true, 2, base.T(ts.Slot, 0))
		err = txb.AddEndorsement(rndEndorsement)
		require.NoError(t, err)
		return txb
	}
	t.Run("+1 slot", func(t *testing.T) {
		ts := predTs.AddSlots(1)
		txb := newTxb(ts)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	// A tag-along produced by a milestone costs transaction.DepositExemptOutputCost in its own attachment
	// cost, like one produced by any other transaction. The builder's prediction, which the proposal checks
	// against the budget, must equal what the milestone attacher computes from the finished transaction,
	// or the sequencer would build milestones over the budget.
	t.Run("+1 slot tag-along output weighted", func(t *testing.T) {
		ts := predTs.AddSlots(1)
		saved := transaction.DepositExemptOutputCostFromSlot
		transaction.DepositExemptOutputCostFromSlot = ts.Slot
		defer func() { transaction.DepositExemptOutputCostFromSlot = saved }()

		txb := newTxb(ts)
		before := txb.AttachmentCost()
		err := txb.AddWithdrawOutput(ledger.NewTagAlongOutput(1, base.RandomChainID(), base.HolderID(addr)))
		require.NoError(t, err)
		predicted := txb.AttachmentCost()
		require.Equal(t, before+transaction.DepositExemptOutputCost, predicted)

		txBytes, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)
		require.NoError(t, err, "the ledger accepts a tag-along output in a sequencer transaction")
		tx, err := transaction.ParseWithPartialValidation(txBytes)
		require.NoError(t, err)
		require.Equal(t, predicted, tx.AttachmentCost(), "builder prediction equals the milestone's own cost")
	})
	t.Run("+100 slots", func(t *testing.T) {
		ts := predTs.AddSlots(100)
		txb := newTxb(ts)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+1000 slots", func(t *testing.T) {
		ts := predTs.AddSlots(1000)
		txb := newTxb(ts)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+1 slot frozen 1 epoch", func(t *testing.T) {
		ts := predTs.AddSlots(1)
		txb := newTxb(ts, 11_000_000)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+100 slots frozen 1 epoch", func(t *testing.T) {
		ts := predTs.AddSlots(100)
		txb := newTxb(ts, 11_000_000)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+1000 slots frozen 1 epoch", func(t *testing.T) {
		ts := predTs.AddSlots(1000)
		txb := newTxb(ts, 11_000_000)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+1 slot frozen 4 epochs", func(t *testing.T) {
		ts := predTs.AddSlots(1)
		txb := newTxb(ts, 11_000_000, 11_000_000, 11_000_000, 11_000_000)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+100 slots frozen 4 epochs", func(t *testing.T) {
		ts := predTs.AddSlots(100)
		txb := newTxb(ts, 11_000_000, 11_000_000, 11_000_000, 11_000_000)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+1000 slots frozen 4 epochs", func(t *testing.T) {
		ts := predTs.AddSlots(1000)
		txb := newTxb(ts, 11_000_000, 11_000_000, 11_000_000, 11_000_000)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+2000 slots frozen 4 epochs", func(t *testing.T) {
		ts := predTs.AddSlots(2000)
		txb := newTxb(ts, 11_000_000, 11_000_000, 11_000_000, 11_000_000)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+100 slot simple tag-along", func(t *testing.T) {
		ts := predTs.AddSlots(99)
		tagAlongOut := ledger.OutputWithID{
			ID:     base.RandomOutputID(ts),
			Output: ledger.NewTagAlongOutput(200, seqID, base.HolderID(ledger.SigLockFromED25519PrivateKey(privKey))),
			//txbuilder_seq.NewWithdrawRequestOutput(seqID, ledger.AddressED25519FromPrivateKey(privKey), 200, 1_000_000, addr),
		}
		ts = ts.AddSlots(1)
		txb := newTxb(ts)
		_, _, err := txb.AddTagAlongInput(tagAlongOut)
		require.NoError(t, err)

		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+1000 slot simple tag_along", func(t *testing.T) {
		ts := predTs.AddSlots(999)
		tagAlongOut := ledger.OutputWithID{
			ID:     base.RandomOutputID(ts),
			Output: ledger.NewTagAlongOutput(200, seqID, base.HolderID(ledger.SigLockFromED25519PrivateKey(privKey))),
		}

		ts = ts.AddSlots(1)
		txb := newTxb(ts, 1_000_000, 1_000_000, 1_000_000, 1_000_000)

		_, _, err := txb.AddTagAlongInput(tagAlongOut)
		require.NoError(t, err)

		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("simple tag_along fail window", func(t *testing.T) {
		ts := predTs.AddSlots(1000)
		tagAlongOut := ledger.OutputWithID{
			ID:     base.RandomOutputID(ts),
			Output: ledger.NewTagAlongOutput(200, seqID, base.HolderID(ledger.SigLockFromED25519PrivateKey(privKey))),
		}
		txb := newTxb(ts.AddSlots(ledger.L(0).TagAlongSlots), 1_000_000, 1_000_000, 1_000_000, 1_000_000)
		_, _, err := txb.AddTagAlongInput(tagAlongOut)
		require.NoError(t, util.MustErrorWith(err, "missed tag-along window"))

		txb = newTxb(ts.AddSlots(ledger.L(0).TagAlongSlots-1), 1_000_000, 1_000_000, 1_000_000, 1_000_000)
		_, _, err = txb.AddTagAlongInput(tagAlongOut)
		require.NoError(t, err)

		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})

	t.Run("+1000 slot withdraw", func(t *testing.T) {
		ts := predTs.AddSlots(999)
		tagAlongOut := ledger.OutputWithID{
			ID:     base.RandomOutputID(ts),
			Output: txbuilder_seq.NewWithdrawRequestOutput(seqID, ledger.SigLockFromED25519PrivateKey(privKey), 200, 40_000_000, addr),
		}
		txb := newTxb(ts.AddSlots(1), 1_000_000, 1_000_000, 1_000_000, 1_000_000)
		_, _, err := txb.AddTagAlongInput(tagAlongOut)
		require.NoError(t, err)

		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("+1000 slot withdraw fail", func(t *testing.T) {
		ts := predTs.AddSlots(999)
		tagAlongOut := ledger.OutputWithID{
			ID:     base.RandomOutputID(ts),
			Output: txbuilder_seq.NewWithdrawRequestOutput(seqID, ledger.SigLockFromED25519PrivateKey(privKey), 200, 40_000_000, addr),
		}
		txb := newTxb(ts.AddSlots(ledger.L(0).TagAlongSlots), 1_000_000, 1_000_000, 1_000_000, 1_000_000)
		_, _, err := txb.AddTagAlongInput(tagAlongOut)
		require.NoError(t, util.MustErrorWith(err, "missed tag-along window"))

		txb = newTxb(ts.AddSlots(ledger.L(0).TagAlongSlots-5), 1_000_000, 1_000_000, 1_000_000, 1_000_000)
		_, _, err = txb.AddTagAlongInput(tagAlongOut)
		require.NoError(t, err)

		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("many withdraw", func(t *testing.T) {
		ts := predTs.AddSlots(1000)
		txb := newTxb(ts.AddSlots(ledger.L(0).TagAlongSlots-1), 1_000_000, 1_000_000, 1_000_000, 1_000_000)

		sender := ledger.SigLockFromED25519PrivateKey(privKey)
		rndWithdraw := func(amount uint64, slot uint32) error {
			tagAlongOut := ledger.OutputWithID{
				ID:     base.RandomOutputID(base.T(slot, 50)),
				Output: txbuilder_seq.NewWithdrawRequestOutput(seqID, sender, 200, 40_000_000, addr),
			}
			_, _, err := txb.AddTagAlongInput(tagAlongOut)
			return err
		}

		const howMany = 29 // 254
		for i := 0; i < howMany; i++ {
			err := rndWithdraw(10_000_000, ts.Slot+uint32(i))
			require.NoError(t, err)
		}

		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
	t.Run("change seq name", func(t *testing.T) {
		ts := predTs.AddSlots(1000)
		txb := newTxb(ts.AddSlots(3), 1_000_000, 1_000_000, 1_000_000, 1_000_000)
		predSeqData, err := ledger.ParseSequencerData(txb.ChainInput().Output)
		require.NoError(t, err)

		tagAlongOut := ledger.OutputWithID{
			ID: base.RandomOutputID(base.T(ts.Slot, 50)),
			Output: txbuilder_seq.NewSeqDataCommandOutput(seqID, ledger.SigLockFromED25519PrivateKey(privKey), 200, predSeqData.Clone(func(sdUpdated *seqdata.SequencerData) {
				sdUpdated.SetName("newName")
			})),
		}

		_, _, err = txb.AddTagAlongInput(tagAlongOut)
		require.NoError(t, err)

		_, _, txString, err := txbtest.BuildAndValidate(txb)
		t.Logf("\n--------- tx --------\n%s", txString)

		require.NoError(t, err)
	})
}

func delegationInit(masterID base.HolderID, seqID base.ChainID, startSlot uint32, maxSeqProfitMargin uint16, maxFreezeEpochs ...byte) ledger.DelegationOutput {
	ret := ledger.MakeDelegationInitOutput(ledger.MakeDelegateInitOutputParams{
		Amount:                 1_000_000_000,
		MasterID:               masterID,
		Target:                 seqID,
		RequiredInflationCut: maxSeqProfitMargin,
		StartSlot:              startSlot,
	})
	delegationInitOid := base.MustNewOutputID(base.RandomTransactionID(false, 2, base.T(startSlot, 50)), 1)

	dout, ok := ledger.AsDelegationOutput(ret, delegationInitOid)
	util.Assertf(ok, "AsDelegationOutput")
	return dout
}

func TestFreezeOneStep(t *testing.T) {
	privKey := testutil.GetTestingPrivateKey()
	addr := ledger.SigLockFromED25519PrivateKey(privKey)
	seqID := base.RandomChainID()
	seqInitBalance := uint64(1_000_000_000) << 8

	predTs := base.T(1000, 50)
	predID := base.MustNewOutputID(base.RandomTransactionID(true, 2, predTs), 0)

	newPredChain := func(requiredSeqProfitMargin uint16, greedy bool, frozen ...int64) *ledger.OutputWithChainID {
		// balance, no inflation, then the frozen-coverage bound cell NewAmounts
		// derives, and one value per frozen epoch
		amounts := append([]int64{int64(seqInitBalance), 0, 0}, frozen...)

		sd := seqdata.New().
			SetName("test_seq").
			SetMinimumFee(1).
			SetSeqProfitMarginPromille(requiredSeqProfitMargin).
			SetGreedy(greedy)

		predChain := ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithAmounts(amounts...).WithLock(addr)
			o.PutConstraint(ledger.NewChainConstraint(seqID, 0, 1000, 0, 0, 1, 0).Bytes(), ledger.ConstraintIndexChain)
			_ = o.MustPushConstraint(ledger.NewSequencerConstraint(0).Bytes())

			_ = o.MustPushConstraint(easyfl.InlineDataBytecode(sd.Bytes()))
		})

		pred, ok := ledger.AsOutputWithChainID(predChain, predID)
		util.Assertf(ok, "AsOutputWithChainID")
		return &pred
	}

	newTxb := func(ts base.LedgerTime, seqProfitMargin uint16, greedy bool, frozen ...int64) *txbuilder_seq.SeqTxBuilder {
		txb, err := txbuilder_seq.New(txbuilder_seq.Params{
			Timestamp:     ts,
			Predecessor:   newPredChain(seqProfitMargin, greedy, frozen...),
			Stem:          nil,
			SignatureType: base.SignatureTypeED25519,
			PrivateKey:    privKey,
			PublicKey:     privKey.Public().(ed25519.PublicKey),
			StateReader:   multistate.DummyStateReader,
		})
		util.AssertNoError(err)
		rndEndorsement := base.RandomTransactionID(true, 2, base.T(ts.Slot, 0))
		err = txb.AddEndorsement(rndEndorsement)
		util.AssertNoError(err)
		return txb
	}

	runTest := func(startSlot uint32, seqProfitMargin, inflationCutByDelegator uint16, greedy bool, maxFreezeEpochs byte, prnTx bool) (errTest error) {
		name := fmt.Sprintf("seqProfit=%d inflationCut=%d greedy=%v maxFreezeEpochs=%d", seqProfitMargin, inflationCutByDelegator, greedy, maxFreezeEpochs)
		t.Run(name, func(t *testing.T) {
			dIn := delegationInit(base.HolderID(addr), seqID, startSlot, inflationCutByDelegator, maxFreezeEpochs)
			//t.Logf("------------\n%s", dIn.LinesHR("    ").String())

			ts := base.MaximumTime(predTs.AddSlots(1), dIn.Timestamp().AddSlots(1))
			txb := newTxb(ts, seqProfitMargin, greedy)

			succIdx, _, err := txb.FreezeDelegation(&dIn)
			if err != nil {
				errTest = err
				return
			}

			txBytes, _, txString, errTx := txbtest.BuildAndValidate(txb)
			if prnTx {
				if errTx != nil {
					t.Logf("------- ERROR: %v\n--------- failing tx --------\n%s", errTx, txString)
				} else {
					t.Logf("--------- valid tx --------\n%s", txString)
				}
			}
			if errTx != nil {
				errTest = err
				return
			}

			tx, err := transaction.ParseWithPartialValidation(txBytes)
			if err != nil {
				errTest = err
				return
			}
			o := tx.MustProducedOutputAt(succIdx)
			oid := tx.OutputID(succIdx)
			dOut, ok := ledger.AsDelegationOutput(o, oid)
			require.True(t, ok)

			// TODO something is fishy. Seq profit projections slightly inconsistent (too good) compared to the produced output

			// calculate profitability of freezing
			inflationOneSlotDelegator := txb.Library.ChainInflationOneSlot(dIn.Output.TokenBalance(), dIn.ID.Slot())
			advance := dOut.Output.TokenBalance() - dIn.Output.TokenBalance() - inflationOneSlotDelegator

			t.Logf("delegation init ID: %s", dIn.ID.String())
			_, _, frozenSlots := dOut.FrozenSlots()
			t.Logf("frozen slots: %d", frozenSlots)
			t.Logf("advance     : %s", util.Th(advance))
			frozenAmount := dIn.Output.TokenBalance() + inflationOneSlotDelegator
			t.Logf("frozen amount: %s", util.Th(frozenAmount))

			inflationOneSlotSeq := txb.Library.ChainInflationOneSlot(seqInitBalance, predTs.Slot)
			seqInflatableBalanceDoNothing := seqInitBalance + inflationOneSlotSeq
			seqInflationDoNothing := txb.Library.ChainInflationMultiStep(seqInflatableBalanceDoNothing, ts.Slot, frozenSlots)
			seqInflatableBalanceFreeze := seqInitBalance + inflationOneSlotSeq - advance + frozenAmount
			seqInflationFreeze := txb.Library.ChainInflationMultiStep(seqInflatableBalanceFreeze, ts.Slot, frozenSlots)
			repaymentSeq := int64(seqInflationFreeze) - int64(seqInflationDoNothing)
			roiSeq := repaymentSeq - int64(advance)
			roiSeqPercent := 100 * (float64(roiSeq) / float64(advance))

			t.Logf("inflatable balance do nothing: %s, inflation: %s", util.Th(seqInflatableBalanceDoNothing), util.Th(seqInflationDoNothing))
			t.Logf("    inflatable balance freeze: %s, inflation: %s", util.Th(seqInflatableBalanceFreeze), util.Th(seqInflationFreeze))
			t.Logf("Repayment: %s", util.Th(repaymentSeq))
			t.Logf("Projected profit by sequencer: %s (%.2f%% of advance)", util.Th(roiSeq), roiSeqPercent)
		})
		return
	}
	var err error
	err = runTest(0, 0, 1000, true, 4, false)
	require.NoError(t, err)
	err = runTest(0, 0, 1000, false, 4, false)
	require.NoError(t, err)
	err = runTest(0, 0, 500, true, 4, false)
	require.NoError(t, err)
	err = runTest(0, 0, 500, false, 4, false)
	require.NoError(t, err)
	err = runTest(0, 10, 980, true, 4, false)
	require.NoError(t, err)
	err = runTest(0, 10, 980, false, 4, false)
	require.NoError(t, err)
	err = runTest(0, 10, 990, false, 4, false)
	require.NoError(t, err)
	err = runTest(0, 5, 995, false, 4, false)
	require.NoError(t, err)
	err = runTest(1000000, 0, 995, false, 4, false)
	require.NoError(t, err)
	err = runTest(1000000, 0, 995, true, 4, false)
	require.NoError(t, err)
	err = runTest(1000000, 0, 0, false, 4, false)
	require.NoError(t, err)
	err = runTest(1000000, 0, 0, true, 4, false)
	require.NoError(t, err)
	err = runTest(0, 10, 990, false, 4, false)
	require.NoError(t, err)
	err = runTest(0, 10, 991, false, 4, false)
	require.NoError(t, util.MustErrorWith(err, "advance required by delegator is loss-making for the sequencer"))
	err = runTest(100_000_000, 10, 990, false, 4, false)
	require.NoError(t, err)
	err = runTest(100_000_000, 10, 991, false, 4, false)
	require.NoError(t, util.MustErrorWith(err, "advance required by delegator is loss-making for the sequencer"))
	err = runTest(100_000_000, 2, 998, false, 4, false)
	require.NoError(t, err)
	err = runTest(100_000_000, 2, 999, false, 4, false)
	require.NoError(t, util.MustErrorWith(err, "advance required by delegator is loss-making for the sequencer"))
	err = runTest(100_000_000, 1, 999, false, 4, false)
	require.NoError(t, err)
	err = runTest(100_000_000, 0, 1000, false, 4, false)
	require.NoError(t, err)
}

type testFreezeMultipleStepsParams struct {
	howManySteps              int
	numDelegations            int
	startSlot                 uint32
	seqProfitMargin           uint16
	inflationCutByDelegator uint16
	greedy                    bool
	maxFreezeEpochs           byte
	prnTx                     bool
	prnEpochStats             bool
	prnSlotStats              bool
}

type _epochStats struct {
	epoch           uint32
	firstSlot       uint32
	nSeqSteps       int
	nFreezes        int
	amountsSeqStart ledger.Amounts
	maxTxBytes      int
}

func TestFreezeMultipleSteps(t *testing.T) {
	privKey := testutil.GetTestingPrivateKey()
	addr := ledger.SigLockFromED25519PrivateKey(privKey)
	seqID := base.RandomChainID()
	seqInitBalance := uint64(1_000_000_000) << 8

	predTs := base.T(1000, 50)
	predID := base.MustNewOutputID(base.RandomTransactionID(true, 2, predTs), 0)

	newPredChain := func(requiredSeqProfitMargin uint16, greedy bool) *ledger.OutputWithChainID {
		sd := seqdata.New().
			SetName("test_seq").
			SetMinimumFee(1).
			SetSeqProfitMarginPromille(requiredSeqProfitMargin).
			SetGreedy(greedy)

		predChain := ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithAmounts(int64(seqInitBalance)).WithLock(addr)
			o.PutConstraint(ledger.NewChainConstraint(seqID, 0, 1000, 0, 0, 1, 0).Bytes(), ledger.ConstraintIndexChain)
			_ = o.MustPushConstraint(ledger.NewSequencerConstraint(0).Bytes())
			_ = o.MustPushConstraint(easyfl.InlineDataBytecode(sd.Bytes()))
		})

		pred, ok := ledger.AsOutputWithChainID(predChain, predID)
		util.Assertf(ok, "AsOutputWithChainID")
		return &pred
	}

	newTxb := func(predChain *ledger.OutputWithChainID, ts base.LedgerTime, seqProfitMargin uint16, greedy bool) *txbuilder_seq.SeqTxBuilder {
		txb, err := txbuilder_seq.New(txbuilder_seq.Params{
			Timestamp:     ts,
			Predecessor:   predChain,
			Stem:          nil,
			SignatureType: base.SignatureTypeED25519,
			PrivateKey:    privKey,
			PublicKey:     privKey.Public().(ed25519.PublicKey),
			StateReader:   multistate.DummyStateReader,
		})
		util.AssertNoError(err)
		rndEndorsement := base.RandomTransactionID(true, 2, base.T(ts.Slot, 0))
		err = txb.AddEndorsement(rndEndorsement)
		util.AssertNoError(err)
		return txb
	}

	var delegations []ledger.DelegationOutput

	runTest := func(par testFreezeMultipleStepsParams) (errTest error) {
		delegations = make([]ledger.DelegationOutput, par.numDelegations)
		for i := range delegations {
			maxFreeze := byte(i) % par.maxFreezeEpochs
			delegations[i] = delegationInit(base.HolderID(addr), seqID, par.startSlot+uint32(i), par.inflationCutByDelegator, maxFreeze)
		}
		seqOut := newPredChain(par.seqProfitMargin, par.greedy)
		var ok bool

		ts := base.T(par.startSlot+uint32(par.numDelegations), 50)
		var txSlot uint32
		var epochStats *_epochStats

		for step := 0; step < par.howManySteps; step++ {
			ts = ts.AddSlots(1)
			txSlot = ts.Slot
			epoch := ledger.L(0).EpochFromSlotDirect(seqID, txSlot, ledger.L(0).DelegationEpochSlots)
			if epochStats == nil || epochStats.epoch != epoch {
				if epochStats != nil && par.prnEpochStats {
					a := seqOut.Output.TokenBalance()
					b := epochStats.amountsSeqStart.TokenBalance()
					var earnings uint64
					if a > b {
						earnings = a - b
					}
					t.Logf("#%3d (%3d)  start slot: %5d freezes: %3d max txBytes: %5d earned: %s   %s",
						epochStats.epoch, epochStats.nSeqSteps, epochStats.firstSlot, epochStats.nFreezes, epochStats.maxTxBytes, util.Th(earnings), epochStats.amountsSeqStart.String())
				}
				epochStats = &_epochStats{
					epoch:           epoch,
					amountsSeqStart: seqOut.Output.Amounts(),
					firstSlot:       txSlot,
				}
			}
			epochStats.nSeqSteps++

			txb := newTxb(seqOut, ts, par.seqProfitMargin, par.greedy)

			unlockableIndices := make([]int, 0)
			nInWindow := 0
			for i := range delegations {
				if delegations[i].IsUnlockableByTargetForFreezing(ts.Slot) {
					unlockableIndices = append(unlockableIndices, i)
				}
				if delegations[i].IsInSafeRevocationWindow(ts.Slot) {
					nInWindow++
				}
			}

			for _, j := range unlockableIndices {
				_, _, err := txb.FreezeDelegation(&delegations[j])
				if err != nil {
					errTest = err
					return
				}
				epochStats.nFreezes++
			}
			txBytes, txid, txString, errTx := txbtest.BuildAndValidate(txb)

			if epochStats.maxTxBytes < len(txBytes) {
				epochStats.maxTxBytes = len(txBytes)
			}
			if errTx != nil {
				t.Logf("------- ERROR: %v\n--------- failing tx --------\n%s", errTx, txString)
			}
			if errTx != nil {
				errTest = errTx
				return
			}

			tx, err := transaction.ParseWithPartialValidation(txBytes)
			if err != nil {
				errTest = err
				return
			}
			for i, j := range unlockableIndices {
				delegations[j], ok = ledger.AsDelegationOutput(tx.MustProducedOutputAt(byte(i)), tx.OutputID(byte(i)))
				require.True(t, ok)
			}

			seqOutIdx := byte(len(unlockableIndices))
			seqOutTmp, ok := ledger.AsOutputWithChainID(tx.MustProducedOutputAt(seqOutIdx), tx.OutputID(seqOutIdx))
			require.True(t, ok)
			seqOut = &seqOutTmp
			if par.prnSlotStats {
				t.Logf("%4d -- %s freeze: %v, safed: %d amounts: %s", step, txid.StringShort(), len(unlockableIndices) > 0, nInWindow, seqOut.Output.Amounts().String())
				for _, j := range unlockableIndices {
					t.Logf("            freeze %d, amounts: %s", j, delegations[j].Output.Amounts().String())
					if par.prnTx {
						t.Logf("\n--------- freeze tx --------\n%s", txString)
					}
				}
			}
		}
		return
	}
	var err error
	par := testFreezeMultipleStepsParams{
		howManySteps:              2000,
		numDelegations:            254,
		startSlot:                 10000,
		seqProfitMargin:           20,
		inflationCutByDelegator: 980,
		greedy:                    false,
		maxFreezeEpochs:           4,
		prnTx:                     false,
		prnSlotStats:              false,
		prnEpochStats:             true,
	}
	err = runTest(par)
	require.NoError(t, err)

}

type (
	testWithUTXODBData struct {
		*testing.T
		masterPrivateKey ed25519.PrivateKey
		masterAddr       ledger.SigLock
		targetPrivateKey ed25519.PrivateKey
		targetAddr       ledger.SigLock
		u                *utxodb.UTXODB
		seqID            base.ChainID
		delegationIDs    []base.ChainID
		revokeRequests   set.Set[base.ChainID]
		// per delegation given an allowance: balance when the request was
		// posted, and how much the sequencer was authorised to take. Used to
		// check the compensation really was charged to the delegation.
		allowanceGranted map[base.ChainID]struct{ balanceAtRequest, allowance uint64 }
	}
)

// utxodbSeqInitBalance is the own balance of the sequencer newTestWithUTXODBData starts; a test
// may lower it and restore it.
var utxodbSeqInitBalance = uint64(1_000_000_000) << 8

func newTestWithUTXODBData(t *testing.T, nDelegations int) (*testWithUTXODBData, base.LedgerTime) {
	u := utxodb.NewUTXODB(genesisPrivateKey)
	seqInitBalance := utxodbSeqInitBalance
	pk, _, addrs := u.GenerateAddressesWithFaucetAmount(314, 2, seqInitBalance*2)
	ret := &testWithUTXODBData{
		T:                t,
		u:                u,
		masterPrivateKey: pk[0],
		masterAddr:       addrs[0],
		targetPrivateKey: pk[1],
		targetAddr:       addrs[1],
		delegationIDs:    make([]base.ChainID, nDelegations),
		revokeRequests:   set.New[base.ChainID](),
		allowanceGranted: make(map[base.ChainID]struct{ balanceAtRequest, allowance uint64 }),
	}
	initTs := base.T(1000, 50)

	// sequencer chain origin
	seqChainOrig, err := ret.u.CreateSequencerChainOrigin(ret.targetPrivateKey, initTs, seqInitBalance)
	require.NoError(t, err)
	ret.seqID = seqChainOrig.ChainID
	t.Logf("seqID: %s", ret.seqID.String())
	ts := seqChainOrig.ID.Timestamp().AddSlots(1)
	txbSeq, err := txbuilder_seq.New(txbuilder_seq.Params{
		Timestamp:     ts,
		Predecessor:   seqChainOrig,
		Stem:          nil,
		SignatureType: base.SignatureTypeED25519,
		PrivateKey:    ret.targetPrivateKey,
		PublicKey:     ret.targetPrivateKey.Public().(ed25519.PublicKey),
		StateReader:   nil,
	})
	require.NoError(t, err)
	rndTxid := base.RandomTransactionID(true, 2, base.T(ts.Slot, 0))
	err = txbSeq.AddEndorsement(rndTxid)
	require.NoError(t, err)
	txBytes, _, _, err := txbtest.BuildAndValidate(txbSeq)
	require.NoError(t, err)
	err = ret.u.AddTransaction(txBytes)
	require.NoError(t, err)

	const delegatedAmount = 1_000_000_000

	for i := range ret.delegationIDs {
		out, err := ret.u.CreateChainOrigin(ret.masterPrivateKey, initTs.AddSlots(uint32(i)), delegatedAmount)
		require.NoError(t, err)

		ret.delegationIDs[i] = out.ChainID
		//t.Logf("delegation %d: %s", i, out.ChainID.String())
	}

	txb := exhelp.New()
	var ts1 base.LedgerTime
	for i := range ret.delegationIDs {
		out := ret.delegationChain(i)
		ts1 = base.MaximumTime(ts1, out.ID.Timestamp())

		_, err = txb.ConsumeOutput(out.Output, out.ID)
		require.NoError(t, err)
		if i == 0 {
			txb.PutSignatureUnlock(0)
		} else {
			err = txb.PutUnlockReference(byte(i), 1, 0)
			require.NoError(t, err)
		}
		txb.PutUnlockParams(byte(i), ledger.ConstraintIndexChain, ledger.NewChainUnlockParams(byte(i)))

		_, err = txb.ProduceOutput(ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.PutConstraint(out.Output.Amounts().Bytes(), ledger.ConstraintIndexAmounts)
			delegateLock := ledger.NewDelegateLock(ret.seqID, base.HolderID(ret.masterAddr), 980)
			o.WithLock(delegateLock)
			o.PutConstraint(ledger.NewChainConstraint(out.ChainID, byte(i), out.OriginSlot, 0, 0, 1, 0).Bytes(), ledger.ConstraintIndexChain)
			o.MustPushConstraint(ledger.DelegateLockState{}.Bytes())
		}))
		require.NoError(t, err)
	}
	txb.SetTimestamp(ts1.AddSlots(1))
	txb.ComputeInputCommitment()
	txb.SignED25519(ret.masterPrivateKey)

	var txString string
	txBytes, _, txString, err = txbtest.BuildAndValidate(txb)
	if err != nil {
		t.Logf("--------- failing tx --------------\n%s", txString)
	}
	require.NoError(t, err)

	err = u.AddTransaction(txBytes)
	require.NoError(t, err)

	return ret, ts
}

func (td *testWithUTXODBData) seqOutput() *ledger.OutputWithChainID {
	ret, err := td.u.SugaredStateReader().GetChainOutputWithChainID(td.seqID)
	util.AssertNoError(err)
	return &ret
}

func (td *testWithUTXODBData) delegationChain(i int) *ledger.OutputWithChainID {
	ret, err := td.u.SugaredStateReader().GetChainOutputWithChainID(td.delegationIDs[i])
	util.AssertNoError(err)
	return &ret
}

func (td *testWithUTXODBData) freezableDelegations(ts base.LedgerTime) []ledger.DelegationOutput {
	ret, err := td.u.SugaredStateReader().GetDelegationsForSequencer(td.seqID, func(o *ledger.DelegationOutput) bool {
		return o.IsUnlockableByTargetForFreezing(ts.Slot)
	})
	util.AssertNoError(err)
	return ret
}

// epoch -> which (delegatio idx, relative slot) to be revokeRequests

var _revokeSchedule = map[uint32][]struct{ d, s uint32 }{
	4:  {{1, 40}},
	5:  {{5, 10}, {3, 35}},
	6:  {{3, 10}},
	8:  {{2, 5}},
	10: {{4, 50}, {6, 60}},
	12: {{1, 40}},
}

// postRevokeRequestsInEpoch creates revocation requests
func (td *testWithUTXODBData) postRevokeRequestsInEpoch(slot uint32) int {
	epoch := ledger.L(0).EpochFromSlotDirect(td.seqID, slot, ledger.L(0).DelegationEpochSlots)
	lst, ok := _revokeSchedule[epoch]
	if !ok {
		return 0
	}
	firstSlot, _ := ledger.L(0).EpochLimits(td.seqID, epoch, ledger.L(0).DelegationEpochSlots)
	nrSlotInEpoch := slot - firstSlot + 1
	nRequests := 0
	for i := range lst {
		if lst[i].s != nrSlotInEpoch {
			continue
		}
		nRequests++
		did := td.delegationIDs[lst[i].d]

		// Half the requests authorise an allowance, so both compensation
		// sources are exercised end-to-end: paid from the request output
		// (allowance 0) and charged to the delegation balance. The ceiling is
		// measured from the delegation output's own slot, so it is exactly
		// what the constraint will accept for as long as that output stands —
		// and it is never below the compensation the sequencer computes at the
		// later slot where it picks the request up.
		var allowance uint64
		if lst[i].d%2 == 0 {
			dOut, err := td.u.SugaredStateReader().GetDelegatedOutput(did)
			util.AssertNoError(err)
			allowance = dOut.AllowanceCeiling()
			td.allowanceGranted[did] = struct{ balanceAtRequest, allowance uint64 }{
				balanceAtRequest: dOut.Output.TokenBalance(),
				allowance:        allowance,
			}
		}

		askStopRequestOutput := txbuilder_seq.NewAskStopDelegationReqOutput(td.seqID, td.masterAddr, did, 500, allowance)
		err := td.u.SendOutput(td.masterPrivateKey, askStopRequestOutput, base.T(slot, 50))
		util.AssertNoError(err)
		td.revokeRequests.Insert(did)
		td.Logf("post revoke request for %s epoch %d, slot %d, slot in epoch: %d, allowance: %s",
			did.StringShort(), epoch, slot, nrSlotInEpoch, util.Th(allowance))
	}
	return nRequests
}

func (td *testWithUTXODBData) tagAlongBacklog() []ledger.OutputWithID {
	ret, err := td.u.SugaredStateReader().GetTagAlongBacklogForSequencer(td.seqID)
	util.AssertNoError(err)
	return ret
}

// TestWithUTXODB takes ~20s when run alone but times out at 300s when run with
// the full test suite because earlier tests consume ~288s of the budget.
// Use: go test -run TestWithUTXODB ./tests/... or increase -timeout to 600s.
func TestWithUTXODB(t *testing.T) {
	const (
		numDelegations = 10
		howManySteps   = 8030
	)
	td, ts := newTestWithUTXODBData(t, numDelegations)
	//t.Logf("----- seq init:\n%s", td.seqOutput().LinesHR("   ").String())

	//var txSize int
	var stats *_epochStats
	revokeRequests := 0

	blacklist := set.New[base.OutputID]()

	for i := 0; i < howManySteps; i++ {
		rdr := td.u.SugaredStateReader()
		seqOut, err := rdr.GetChainOutputWithID(td.seqID)
		require.NoError(t, err)

		ts = ts.AddSlots(1)
		txSlot := ts.Slot

		epoch := ledger.L(0).EpochFromSlotDirect(td.seqID, ts.Slot, ledger.L(0).DelegationEpochSlots)
		if stats == nil || epoch != stats.epoch {
			if stats != nil {
				t.Logf("%4d (%5d + %3d slots), freezes: %3d   maxTx: %5d    %s",
					stats.epoch, stats.firstSlot, stats.nSeqSteps, stats.nFreezes, stats.maxTxBytes, stats.amountsSeqStart.String())
			}
			stats = &_epochStats{
				epoch:           epoch,
				firstSlot:       txSlot,
				amountsSeqStart: seqOut.Output.Amounts(),
			}
		}
		stats.nSeqSteps++
		freezable := td.freezableDelegations(ts)

		txb, err := txbuilder_seq.NewWithSequencerID(ts, td.seqID, td.targetPrivateKey, rdr)
		require.NoError(t, err)
		err = txb.AddEndorsement(base.RandomTransactionID(true, 2, base.T(ts.Slot, 0)))
		require.NoError(t, err)

		// non-deterministic
		for _, dIn := range freezable {
			_, _, err = txb.FreezeDelegation(&dIn)
			require.NoError(t, err)
			stats.nFreezes++
		}

		tagAlongBacklog := td.tagAlongBacklog()
		for _, o := range tagAlongBacklog {
			if blacklist.Contains(o.ID) {
				continue
			}
			_, valid, err := txb.AddTagAlongInput(o)
			if !valid || err != nil {
				if !valid {
					t.Logf("   %s PERMANENTLY cannot add tag-along, reason = '%v'", o.ID.StringShort(), err)
					blacklist.Insert(o.ID)
				} else {
					t.Logf("   %s TEMPORARY cannot add tag-along, reason = '%v'", o.ID.StringShort(), err)
				}
			} else {
				t.Logf("   %s tag-along output has been added", o.ID.StringShort())
			}
		}
		txBytes, _, txString, err := txbtest.BuildAndValidate(txb)
		if err != nil {
			t.Logf("--------- failing tx --------------\n%s", txString)
		}
		require.NoError(t, err)
		err = td.u.AddTransaction(txBytes)
		if stats.maxTxBytes < len(txBytes) {
			stats.maxTxBytes = len(txBytes)
		}

		revokeRequests += td.postRevokeRequestsInEpoch(txSlot)
	}
	numTotalDelegations := 0
	numRevoked := 0
	numSafeRevocation := 0
	numChargedToDelegation := 0
	ts = ts.AddSlots(1)
	t.Logf("-------------%s -----------", ts.String())
	td.u.SugaredStateReader().IterateDelegatedOutputs(td.seqID, func(o *ledger.DelegationOutput) bool {
		numTotalDelegations++
		if o.IsMarkedOnHold() {
			numRevoked++
		}
		if o.IsInSafeRevocationWindow(ts.Slot) {
			numSafeRevocation++
		}
		t.Logf("   %s  %s  revokeRequests: %v,  safe: %v,  marked frozen: %v,  feezable: %v",
			o.ChainID.StringShort(), o.ID.StringShort(), o.IsMarkedOnHold(),
			o.IsInSafeRevocationWindow(ts.Slot), o.IsMarkedFrozen(), o.IsUnlockableByTargetForFreezing(ts.Slot))

		if o.IsMarkedOnHold() {
			require.True(t, td.revokeRequests.Contains(o.ChainID))
		}
		// where an allowance was authorised and the stop went through, the
		// compensation must have come out of the delegation balance. Without
		// this the allowance requests could all be silently rejected and the
		// counts above would look unchanged.
		if g, ok := td.allowanceGranted[o.ChainID]; ok && o.IsMarkedOnHold() {
			require.EqualValues(t, g.balanceAtRequest-g.allowance, o.Output.TokenBalance(),
				"delegation %s: allowance %s was not charged to the balance",
				o.ChainID.StringShort(), util.Th(g.allowance))
			numChargedToDelegation++
		}
		return true
	})
	require.Greater(t, numChargedToDelegation, 0, "no askstop was paid out of a delegation balance")
	t.Logf(`---------------------------
     total delegations :     %d
     revoked:                %d
     revoke requests:        %d
     safe revocation window: %d`, numTotalDelegations, numRevoked, revokeRequests, numSafeRevocation)

	//require.EqualValues(t, numRevoked, revokeRequests)
	//require.EqualValues(t, numRevoked, len(td.revokeRequests))
}

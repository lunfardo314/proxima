package tests

import (
	"crypto/ed25519"
	"encoding/binary"
	"testing"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util/testutil"
	"github.com/lunfardo314/proxima/util/testutil/txbtest"
	"github.com/stretchr/testify/require"
)

// A sequencer whose balance is below the advance for the full span re-freezes an expired
// delegation for the longest span it can pay, instead of failing the freeze for good. The
// shortened freeze must be a valid transaction by the ledger. Only when even one epoch is
// unaffordable is the freeze refused as permanently invalid.
func TestFreezeAffordableSpan(t *testing.T) {
	privKey := testutil.GetTestingPrivateKey()
	addr := ledger.SigLockFromED25519PrivateKey(privKey)
	seqID := base.RandomChainID()
	const share = 950 // non-greedy: everything above the sequencer's 50 promille margin

	// a hand-made sequencer chain output with the given balance
	newSeqOut := func(balance uint64) *ledger.Output {
		sd := seqdata.New().SetName("test").SetMinimumFee(1).SetSeqProfitMarginPromille(50)
		return ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithAmounts(int64(balance), 0, 0).WithLock(addr)
			o.PutConstraint(ledger.NewChainConstraint(seqID, 0, 1000, 0, 0, 1, 0).Bytes(), ledger.ConstraintIndexChain)
			_ = o.MustPushConstraint(ledger.NewSequencerConstraint(0).Bytes())
			_ = o.MustPushConstraint(easyfl.InlineDataBytecode(sd.Bytes()))
		})
	}
	// a builder on the predecessor, sitting one slot before ts
	var rdr multistate.IndexedStateReader = multistate.DummyStateReader
	newTxb := func(ts base.LedgerTime, predChain *ledger.Output) *txbuilder_seq.SeqTxBuilder {
		predID := base.MustNewOutputID(base.RandomTransactionID(true, 2, base.T(ts.Slot-1, 50)), 0)
		pred, ok := ledger.AsOutputWithChainID(predChain, predID)
		require.True(t, ok)
		txb, err := txbuilder_seq.New(txbuilder_seq.Params{
			Timestamp:     ts,
			Predecessor:   &pred,
			SignatureType: base.SignatureTypeED25519,
			PrivateKey:    privKey,
			PublicKey:     privKey.Public().(ed25519.PublicKey),
			StateReader:   rdr,
		})
		require.NoError(t, err)
		require.NoError(t, txb.AddEndorsement(base.RandomTransactionID(true, 2, base.T(ts.Slot, 0))))
		return txb
	}
	// the builder measures the storage deposit on the predecessor's layout, so the predecessor
	// must carry what a milestone writes (index values, capital fields): it is the sequencer output
	// of a plain milestone, given the balance
	var proto *ledger.Output
	newSeqTxb := func(ts base.LedgerTime, balance uint64) *txbuilder_seq.SeqTxBuilder {
		if proto == nil {
			txb := newTxb(ts, newSeqOut(base.MPROX))
			_, _, txString, err := txbtest.BuildAndValidate(txb)
			require.NoError(t, err, txString)
			for _, o := range txb.ProducedOutputs {
				if o.IsSequencerOutput() {
					proto = o
				}
			}
			require.NotNil(t, proto)
		}
		return newTxb(ts, proto.Clone(func(o *ledger.OutputBuilder) { o.PutAmounts(int64(balance)) }))
	}

	// a delegation of 1M PROX, frozen once by a rich sequencer for its maximum span: its frozen
	// coverage alone lifts the sequencer over the coverage bound of a fresh freeze
	dInit := ledger.MakeDelegationInitOutput(ledger.MakeDelegateInitOutputParams{
		Amount:               base.MPROX,
		MasterID:             base.HolderID(addr),
		Target:               seqID,
		RequiredInflationCut: 50,
		StartSlot:            1000,
	})
	dInitOut, ok := ledger.AsDelegationOutput(dInit, base.MustNewOutputID(base.RandomTransactionID(false, 2, base.T(1000, 50)), 1))
	require.True(t, ok)
	ts1 := base.T(1001, 60)
	frozenOut, err := dInitOut.MakeDelegationFreezeOutput(ts1, dInitOut.FreezeUntilMax(ts1), 1, share)
	require.NoError(t, err)
	dFrozen, ok := ledger.AsDelegationOutput(frozenOut, base.MustNewOutputID(base.RandomTransactionID(true, 2, ts1), 1))
	require.True(t, ok)

	// the first slot after the freeze expired and its safe revocation window passed
	ts := base.T(dFrozen.UnfreezeSlot(), 60)
	for !dFrozen.IsUnlockableByTargetForFreezing(ts.Slot) {
		ts = ts.AddSlots(1)
	}
	lib := ledger.L(ts.Slot)
	txEpoch := lib.EpochFromSlotDirect(seqID, ts.Slot, dFrozen.EpochSlots())
	fullEpochs := dFrozen.FreezeUntilMax(ts) - txEpoch + 1
	fullAdvance := dFrozen.AdvanceForShare(ts, fullEpochs, share)
	oneEpochAdvance := dFrozen.AdvanceForShare(ts, 1, share)
	require.Greater(t, fullAdvance, oneEpochAdvance)
	// what the freeze must leave on the sequencer output: the minimum own balance of a chain started
	// from library upgrade 6 on (every chain of a ledger with the upgrades folded), far above the
	// storage deposit
	minOwnBin, err := lib.EvalFromSource(nil, "_prox(constMinSequencerOriginBalanceProx)")
	require.NoError(t, err)
	reserve := binary.BigEndian.Uint64(minOwnBin)
	require.Greater(t, reserve, lib.MinimumStorageDeposit(newSeqTxb(ts, fullAdvance).ChainInput().Output))

	t.Run("half the full advance: shorter span, valid", func(t *testing.T) {
		txb := newSeqTxb(ts, reserve+fullAdvance/2)
		succIdx, valid, err := txb.FreezeDelegation(&dFrozen)
		require.NoError(t, err)
		require.True(t, valid)

		// the successor is frozen for the longest span whose advance fits what is available
		succ, ok := ledger.AsDelegationOutput(txb.ProducedOutputs[succIdx], base.MustNewOutputID(base.RandomTransactionID(true, 2, ts), succIdx))
		require.True(t, ok)
		epochs := succ.LastFrozenEpoch - txEpoch + 1
		require.Less(t, epochs, fullEpochs)
		require.GreaterOrEqual(t, epochs, uint32(1))
		require.LessOrEqual(t, dFrozen.AdvanceForShare(ts, epochs, share), fullAdvance/2)
		// longest: one more epoch would have taken the output under the minimum
		require.Greater(t, dFrozen.AdvanceForShare(ts, epochs+1, share), fullAdvance/2)

		_, _, txString, err := txbtest.BuildAndValidate(txb)
		require.NoError(t, err, txString)
	})

	t.Run("full advance available: full span", func(t *testing.T) {
		txb := newSeqTxb(ts, reserve+fullAdvance)
		succIdx, valid, err := txb.FreezeDelegation(&dFrozen)
		require.NoError(t, err)
		require.True(t, valid)
		succ, ok := ledger.AsDelegationOutput(txb.ProducedOutputs[succIdx], base.MustNewOutputID(base.RandomTransactionID(true, 2, ts), succIdx))
		require.True(t, ok)
		require.Equal(t, dFrozen.FreezeUntilMax(ts), succ.LastFrozenEpoch)
		_, _, txString, err := txbtest.BuildAndValidate(txb)
		require.NoError(t, err, txString)
	})

	t.Run("one epoch unaffordable: permanently invalid, builder unchanged", func(t *testing.T) {
		// half of it: the slot's inflation, which the sequencer output earns too, does not close the gap
		txb := newSeqTxb(ts, reserve+oneEpochAdvance/2)
		consumedBefore := len(txb.ConsumedOutputs)
		_, valid, err := txb.FreezeDelegation(&dFrozen)
		require.Error(t, err)
		require.False(t, valid)
		require.Equal(t, consumedBefore, len(txb.ConsumedOutputs))
	})

	// A top-up of the running freeze prepays the advance on the amount. Paid out of the balance the
	// sequencer output must keep, it would make the whole milestone invalid, and as nothing blames the
	// request for that, every later milestone too: the request is refused for now, the milestone stands.
	t.Run("top-up", func(t *testing.T) {
		ts := ts1.AddSlots(1)
		const amount = base.MPROX
		_, _, epochs := dFrozen.FrozenEpochs(ts)
		advance := dFrozen.AdvanceOnAmount(amount, ts, epochs, share)
		req := ledger.OutputWithID{
			ID:     base.MustNewOutputID(base.RandomTransactionID(false, 1, base.T(ts.Slot-1, 70)), 0),
			Output: txbuilder_seq.NewTopUpDelegationReqOutput(seqID, addr, dFrozen.ChainID, amount),
		}
		rdr = oneChainReader{IndexedStateReader: multistate.DummyStateReader, o: &dFrozen}

		for _, tt := range []struct {
			balance  uint64
			accepted bool
		}{
			{reserve + advance/2, false},
			{reserve + advance, true},
		} {
			txb := newSeqTxb(ts, tt.balance)
			_, valid, err := txb.AddTagAlongInput(req)
			require.True(t, valid, "%v", err)
			if tt.accepted {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, "not enough token balance for advance")
			}
			_, _, txString, err := txbtest.BuildAndValidate(txb)
			require.NoError(t, err, txString)
		}
	})
}

// oneChainReader is a state holding one chain output, the delegation.
type oneChainReader struct {
	multistate.IndexedStateReader
	o *ledger.DelegationOutput
}

func (r oneChainReader) GetUTXOForChainID(id base.ChainID) (*ledger.OutputDataWithID, error) {
	if id != r.o.ChainID {
		return nil, multistate.ErrNotFound
	}
	return &ledger.OutputDataWithID{ID: r.o.ID, Data: r.o.Output.Bytes()}, nil
}

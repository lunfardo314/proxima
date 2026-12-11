package txinput_queue

import (
	"crypto/ed25519"
	"testing"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util/testutil"
	"github.com/stretchr/testify/require"
)

// TestSignersChainRefusesAnotherChainsID checks the input gate against a forged chain claim: a
// milestone signed by the controller of its own chain whose sequencer output names another chain. The
// predecessor is locked to the signer, and partial validation, the only one before the pace check,
// checks neither the chain ID against the predecessor nor the inputs. Taken as the claimed chain it
// would be paced, and recorded, as that chain, and the real sequencer's milestones close to it would
// be dropped. It must count as no chain at all.
func TestSignersChainRefusesAnotherChainsID(t *testing.T) {
	ledger.InitWithTestingLedgerData(ledger.WithFoldedUpgrades(len(ledger.Upgrades)))
	attacker := testutil.GetTestingPrivateKey(800)
	attAddr := ledger.SigLockFromED25519PrivateKey(attacker)
	attChain := base.RandomChainID()
	victimChain := base.RandomChainID()
	ts := base.T(1000, 40)

	pred := ledger.NewOutput(func(o *ledger.OutputBuilder) {
		o.WithAmounts(int64(50_000 * base.PROX)).WithLock(attAddr)
		o.PutConstraint(ledger.NewChainConstraint(attChain, 0, 1, 0, 0, 5, 0).Bytes(), ledger.ConstraintIndexChain)
		o.MustPushConstraint(ledger.NewSequencerConstraint(1).Bytes())
		o.MustPushConstraint(easyfl.InlineDataBytecode(seqdata.New().Bytes()))
		o.MustPushConstraint(ledger.SeqExtensionBytecode(nil, attacker.Public().(ed25519.PublicKey)))
	})
	predWithID, ok := ledger.AsOutputWithChainID(pred, base.MustNewOutputID(base.RandomTransactionID(true, 0, base.T(1000, 10)), 0))
	require.True(t, ok)

	txb, err := txbuilder_seq.New(txbuilder_seq.Params{
		Timestamp:     ts,
		Predecessor:   &predWithID,
		SignatureType: base.SignatureTypeED25519,
		PrivateKey:    attacker,
		PublicKey:     attacker.Public().(ed25519.PublicKey),
	})
	require.NoError(t, err)
	require.NoError(t, txb.AddEndorsement(base.RandomTransactionID(true, 0, base.T(1000, 0))))
	_, _, err = txb.BytesWithInputLoader()
	require.NoError(t, err)

	// the sequencer output now claims the victim's chain; signed again by the attacker
	idx := txb.TxData.SequencerOutputIndex
	o, err := ledger.OutputFromBytes(txb.TxData.OutputBytes[idx])
	require.NoError(t, err)
	cc := o.ChainConstraint()
	txb.TxData.OutputBytes[idx] = o.Clone(func(b *ledger.OutputBuilder) {
		b.PutConstraint(ledger.NewChainConstraint(victimChain, cc.PredecessorInputIndex, cc.OriginSlot,
			cc.CumulativeChainInflation, cc.CumulativeBranchBonus, cc.TransitionCounter, cc.BranchCounter).Bytes(), ledger.ConstraintIndexChain)
	}).Bytes()
	txb.ComputeInputCommitment()
	txb.SignED25519(attacker)

	tx, err := transaction.Parse(txb.TxBuilder.Bytes())
	require.NoError(t, err)
	require.NoError(t, tx.ValidatePartialContext(true), "passes stage 1 of the input queue")
	holderID, err := tx.HolderID()
	require.NoError(t, err)
	lookup := func(oid base.OutputID, _ base.ChainID) *ledger.Output {
		if oid == predWithID.ID {
			return pred
		}
		return nil
	}
	_, own := signersChain(tx, holderID, lookup)
	require.False(t, own, "a chain ID the predecessor does not carry is only a claim")
}

// claimTestEnvironment gives the input queue a memDAG of the given vertices and no LRB.
type claimTestEnvironment struct {
	environment
	vids map[base.TransactionID]*vertex.WrappedTx
}

func (e *claimTestEnvironment) GetVertex(txid base.TransactionID) *vertex.WrappedTx {
	return e.vids[txid]
}
func (e *claimTestEnvironment) GetLatestReliableBranch() *multistate.BranchData { return nil }
func (e *claimTestEnvironment) LRBStateReader() multistate.IndexedStateReader { return nil }

// TestSignersChainTrustsOnlyValidatedOrAdmitted checks which memDAG outputs the input gate takes as a
// chain predecessor. A vertex enters the memDAG before it is validated, so an unvalidated one holds
// whatever its sender wrote: a transaction carrying an output of another sequencer's chain locked to
// its own key, followed by a milestone spending that output, would otherwise pass as that sequencer
// and fill its pace record. An unvalidated vertex is trusted only when the queue admitted its
// transaction as the same chain's own milestone, which is what a new controller's first milestones
// need: they extend the outgoing controller's latest milestone before it is validated.
func TestSignersChainTrustsOnlyValidatedOrAdmitted(t *testing.T) {
	ledger.InitWithTestingLedgerData(ledger.WithFoldedUpgrades(len(ledger.Upgrades)))
	oldKey := testutil.GetTestingPrivateKey(810)
	newKey := testutil.GetTestingPrivateKey(811)
	chainID := base.RandomChainID()
	otherChain := base.RandomChainID()

	// milestone builds key's milestone on pred at tick of slot 1000, its sequencer output rewritten by
	// alter, if any, and signed again
	milestone := func(pred *ledger.OutputWithChainID, key ed25519.PrivateKey, tick uint8, alter func(*ledger.OutputBuilder)) *transaction.Transaction {
		txb, err := txbuilder_seq.New(txbuilder_seq.Params{
			Timestamp:     base.T(1000, tick),
			Predecessor:   pred,
			SignatureType: base.SignatureTypeED25519,
			PrivateKey:    key,
			PublicKey:     key.Public().(ed25519.PublicKey),
		})
		require.NoError(t, err)
		require.NoError(t, txb.AddEndorsement(base.RandomTransactionID(true, 0, base.T(1000, 0))))
		_, _, err = txb.BytesWithInputLoader()
		require.NoError(t, err)
		if alter != nil {
			idx := txb.TxData.SequencerOutputIndex
			o, err := ledger.OutputFromBytes(txb.TxData.OutputBytes[idx])
			require.NoError(t, err)
			txb.TxData.OutputBytes[idx] = o.Clone(alter).Bytes()
			txb.ComputeInputCommitment()
			txb.SignED25519(key)
		}
		tx, err := transaction.Parse(txb.TxBuilder.Bytes())
		require.NoError(t, err)
		require.NoError(t, tx.ValidatePartialContext(true))
		return tx
	}
	seqOut := func(tx *transaction.Transaction) *ledger.OutputWithChainID {
		o := tx.SequencerOutput()
		ret, ok := ledger.AsOutputWithChainID(o.Output, o.ID)
		require.True(t, ok)
		return &ret
	}

	pred := ledger.NewOutput(func(o *ledger.OutputBuilder) {
		o.WithAmounts(int64(50_000 * base.PROX)).WithLock(ledger.SigLockFromED25519PrivateKey(oldKey))
		o.PutConstraint(ledger.NewChainConstraint(chainID, 0, 1, 0, 0, 5, 0).Bytes(), ledger.ConstraintIndexChain)
		o.MustPushConstraint(ledger.NewSequencerConstraint(1).Bytes())
		o.MustPushConstraint(easyfl.InlineDataBytecode(seqdata.New().Bytes()))
		o.MustPushConstraint(ledger.SeqExtensionBytecode(nil, oldKey.Public().(ed25519.PublicKey)))
	})
	predWithID, ok := ledger.AsOutputWithChainID(pred, base.MustNewOutputID(base.RandomTransactionID(true, 0, base.T(1000, 10)), 0))
	require.True(t, ok)

	// the outgoing controller's last milestone moves the chain to the new key; the new controller's
	// first milestone extends it before it is validated
	handoff := milestone(&predWithID, oldKey, 40, func(b *ledger.OutputBuilder) {
		b.PutLock(ledger.SigLockFromED25519PrivateKey(newKey))
	})
	first := milestone(seqOut(handoff), newKey, 50, nil)
	newHolder, err := first.HolderID()
	require.NoError(t, err)

	env := &claimTestEnvironment{vids: map[base.TransactionID]*vertex.WrappedTx{handoff.ID(): vertex.NewVertex(handoff).Wrap()}}
	q := &TxInputQueue{environment: env, seqAdmitted: make(map[base.TransactionID]base.ChainID)}

	_, own := signersChain(first, newHolder, q.knownOutput)
	require.False(t, own, "an unvalidated vertex the queue did not admit is not trusted")

	q.seqAdmitted[handoff.ID()] = otherChain
	_, own = signersChain(first, newHolder, q.knownOutput)
	require.False(t, own, "admitted as another chain's milestone: its outputs of this chain are not trusted")

	q.seqAdmitted[handoff.ID()] = chainID
	got, own := signersChain(first, newHolder, q.knownOutput)
	require.True(t, own, "the new controller's first milestone extends an admitted milestone of its chain")
	require.Equal(t, chainID, got)
}

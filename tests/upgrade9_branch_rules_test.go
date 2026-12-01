package tests

import (
	"crypto/ed25519"
	"testing"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/easyfl/tuples"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/testutil"
	"github.com/lunfardo314/proxima/util/vrf"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

// The rules of library upgrade 9 (kb/library_upgrade9.md) on real branches built by the
// sequencer's builder, on the test genesis, which folds every listed upgrade.

// u9State is a state with the genesis sequencer (the bootstrap chain) branching one slot at a
// time, and a builder of its branches.
type u9State struct {
	t      *testing.T
	store  *common.InMemoryKVStore
	state  *multistate.Updatable
	seqID  base.ChainID
	addr   ledger.SigLock
	branch func(slot uint32, alter func(txb *txbuilder_seq.SeqTxBuilder), apply bool) (*transaction.Transaction, error)
}

func newU9State(t *testing.T) *u9State {
	require.True(t, ledger.L(0).HasUpgrade9())
	ret := &u9State{t: t, store: common.NewInMemoryKVStore(), addr: ledger.SigLockFromED25519PrivateKey(genesisPrivateKey)}
	var genesisRoot common.VCommitment
	ret.seqID, genesisRoot = multistate.InitStateStoreFromGlobals(ret.store)
	ret.state = multistate.MustNewUpdatable(ret.store, genesisRoot)

	// builds the genesis sequencer's branch at slot on the current state, applies alter, signs again
	// and validates; applies it to the state when apply is set and it is valid
	ret.branch = func(slot uint32, alter func(txb *txbuilder_seq.SeqTxBuilder), apply bool) (*transaction.Transaction, error) {
		txb, err := txbuilder_seq.NewWithSequencerID(base.T(slot, 0), ret.seqID, genesisPrivateKey, ret.reader())
		require.NoError(t, err)
		_, _, err = txb.BytesWithInputLoader()
		require.NoError(t, err)
		if alter != nil {
			alter(txb)
			txb.ComputeInputCommitment()
			txb.SignED25519(genesisPrivateKey)
		}
		tx, err := transaction.ParseAndValidate(txb.TxBuilder.Bytes(), txb.LoadInputBytes)
		if err == nil && apply {
			require.NoError(t, ret.state.Update(tx.StateMutations(), nil))
		}
		return tx, err
	}
	return ret
}

func (s *u9State) reader() multistate.SugaredStateReader {
	return multistate.MustNewSugaredReadableState(s.store, s.state.Root())
}

// seqOutput is the branch's sequencer output and its index among the outputs.
func seqOutputOf(t *testing.T, txb *txbuilder_seq.SeqTxBuilder) (*ledger.Output, byte) {
	idx := txb.TxData.SequencerOutputIndex
	o, err := ledger.OutputFromBytes(txb.TxData.OutputBytes[idx])
	require.NoError(t, err)
	return o, idx
}

// withInflation rewrites the sequencer output of a branch to carry inflation, split into chain
// inflation and bonus on the chain constraint's cumulative counters as given.
func withInflation(t *testing.T, txb *txbuilder_seq.SeqTxBuilder, chainInflation, bonus uint64) {
	o, idx := seqOutputOf(t, txb)
	cc := o.ChainConstraint()
	pc := txb.ChainInput().Output.ChainConstraint()
	inflation := chainInflation + bonus
	txb.TxData.OutputBytes[idx] = o.Clone(func(b *ledger.OutputBuilder) {
		b.PutAmounts(int64(o.TokenBalance()-o.Inflation()+inflation), int64(inflation))
		b.PutConstraint(ledger.NewChainConstraint(cc.ChainID, cc.PredecessorInputIndex, cc.OriginSlot,
			pc.CumulativeChainInflation+chainInflation, pc.CumulativeBranchBonus+bonus,
			cc.TransitionCounter, cc.BranchCounter).Bytes(), ledger.ConstraintIndexChain)
	}).Bytes()
}

// withExtension replaces the extension element of the branch's sequencer output.
func withExtension(t *testing.T, txb *txbuilder_seq.SeqTxBuilder, ext []byte) {
	o, idx := seqOutputOf(t, txb)
	txb.TxData.OutputBytes[idx] = o.Clone(func(b *ledger.OutputBuilder) {
		b.PutConstraint(ext, ledger.SeqExtensionFixedIndex)
	}).Bytes()
}

// A bonus other than 1 PROX is refused by the cumulative counters, checked first; the bonus paid
// instead of chain inflation by the inflation amount.
//
// A branch's sequencer output carries exactly one slot of chain inflation on its predecessor plus
// the fixed 1 PROX bonus (invariant D10), split so on the cumulative counters; there is no salt.
// Every sequencer output carries the capital fields, set when its chain enters a slot.
func TestUpgrade9BranchInflationAndCapitalFields(t *testing.T) {
	s := newU9State(t)
	lib := ledger.L(1)

	predChain, err := s.reader().GetChainOutputWithChainID(s.seqID)
	require.NoError(t, err)
	predInflatable := predChain.Output.TokenBalance() + uint64(predChain.Output.FrozenCoverage(0))

	tx, err := s.branch(1, nil, true)
	require.NoError(t, err)
	out := tx.SequencerOutput().Output
	chainInflation := lib.ChainInflationOneSlot(predInflatable, predChain.ID.Slot())
	require.Positive(t, chainInflation)
	require.EqualValues(t, chainInflation+ledger.BranchBonus, out.Inflation())
	cc := out.ChainConstraint()
	require.EqualValues(t, chainInflation, cc.CumulativeChainInflation)
	require.EqualValues(t, ledger.BranchBonus, cc.CumulativeBranchBonus)
	require.Empty(t, tx.MustBytesAtPath(ledger.PathToTxConstraints), "no salt is revealed from upgrade 9")

	f, ok := ledger.SeqCapitalFieldsOf(out)
	require.True(t, ok)
	require.Equal(t, ledger.SeqCapitalFields{E1: predInflatable, E2: 0, Branch: true}, f)
	require.Zero(t, ledger.LotteryCapital(out), "the genesis output carries no capital fields")

	// the next branch extends the first one: its chain entered slot 1 through its own branch, so it
	// sits out, lottery capital 0
	firstOut := out
	tx, err = s.branch(2, nil, true)
	require.NoError(t, err)
	f, _ = ledger.SeqCapitalFieldsOf(tx.SequencerOutput().Output)
	require.Equal(t, ledger.SeqCapitalFields{E1: firstOut.TokenBalance(), E2: 0, Branch: true}, f)

	refused := func(name, msg string, alter func(txb *txbuilder_seq.SeqTxBuilder)) {
		t.Run(name, func(t *testing.T) {
			_, err := s.branch(3, alter, false)
			require.Error(t, err)
			require.NoError(t, util.MustErrorWith(err, msg))
		})
	}
	t.Run("the honest branch", func(t *testing.T) {
		_, err := s.branch(3, nil, false)
		require.NoError(t, err)
	})
	refused("a bonus one mote more", "wrong cumulative chain inflation", func(txb *txbuilder_seq.SeqTxBuilder) {
		withInflation(t, txb, txb.BranchInflationAmount()-ledger.BranchBonus, ledger.BranchBonus+1)
	})
	refused("a bonus one mote less", "wrong cumulative chain inflation", func(txb *txbuilder_seq.SeqTxBuilder) {
		withInflation(t, txb, txb.BranchInflationAmount()-ledger.BranchBonus, ledger.BranchBonus-1)
	})
	refused("the bonus instead of chain inflation", "wrong inflation amount", func(txb *txbuilder_seq.SeqTxBuilder) {
		withInflation(t, txb, 0, ledger.BranchBonus)
	})
	refused("chain inflation without the bonus", "wrong cumulative chain inflation", func(txb *txbuilder_seq.SeqTxBuilder) {
		withInflation(t, txb, txb.BranchInflationAmount()-ledger.BranchBonus, 0)
	})

	// capital fields of the branch at slot 3, entering from the branch of slot 2
	predOut, err := s.reader().GetChainOutputWithChainID(s.seqID)
	require.NoError(t, err)
	honest := ledger.NextSeqCapitalFields(predOut.Output, predOut.ID.Slot(), 3, true)
	for _, c := range []struct {
		name string
		f    ledger.SeqCapitalFields
	}{
		{"E1 one mote off", ledger.SeqCapitalFields{E1: honest.E1 + 1, E2: honest.E2, Branch: true}},
		{"E2 one mote off", ledger.SeqCapitalFields{E1: honest.E1, E2: honest.E2 + 1, Branch: true}},
		{"the flag cleared", ledger.SeqCapitalFields{E1: honest.E1, E2: honest.E2}},
	} {
		refused("capital fields: "+c.name, "wrong capital fields", func(txb *txbuilder_seq.SeqTxBuilder) {
			withExtension(t, txb, ledger.SeqExtensionWithCapitalBytecode(nil, c.f))
		})
	}
	refused("an extension without the capital fields", "sequencer extension must hold the capital fields", func(txb *txbuilder_seq.SeqTxBuilder) {
		commitmentOnly := tuples.EmptyTupleEditable(256)
		commitmentOnly.MustPush(nil)
		withExtension(t, txb, easyfl.InlineDataBytecode(commitmentOnly.Tuple().Bytes()))
	})
}

// With the production gate a branch is valid only in the slots where bytes 8-15 of its VRF output
// are below 2^64/3; the builder's honest branch is refused in the others; the first branch after
// genesis, on the genesis stem, is exempt. Over 24 slots both cases
// occur with overwhelming probability (each slot is eligible with probability 1/3).
func TestUpgrade9EligibilityGate(t *testing.T) {
	extraLedgerOptions = []ledger.ParametersOption{ledger.WithProductionBranchGate()}
	reinitTestLedger()
	t.Cleanup(func() {
		extraLedgerOptions = nil
		reinitTestLedger()
	})
	require.Equal(t, ledger.ProductionBranchEligibilityGate, ledger.BranchEligibilityGate)

	s := newU9State(t)
	// the first branch after genesis distributes the supply: exempt from the gate
	_, err := s.branch(1, nil, true)
	require.NoError(t, err)

	var eligible, refused int
	for slot := uint32(2); slot <= 25; slot++ {
		tx, err := s.branch(slot, nil, true)
		if err == nil {
			stem, ok := tx.StemOutput().Output.StemLock()
			require.True(t, ok)
			beta, err := vrf.ProofToHash(stem.VRFProof)
			require.NoError(t, err)
			require.True(t, ledger.BranchEligible(beta), "slot %d", slot)
			eligible++
			continue
		}
		require.NoError(t, util.MustErrorWith(err, "branch not eligible in this slot"), "slot %d", slot)
		refused++
	}
	require.Positive(t, eligible)
	require.Positive(t, refused)
	t.Logf("eligible %d, refused %d of 24 slots", eligible, refused)
}

// R2: a branch of any chain but the bootstrap one extends a milestone, not a branch, of the parent
// branch's slot or later. R1: a milestone in the pre-branch zone (after tick 102) does not extend
// the sequencer's own branch. The branch records its lottery capital as E2. Checked with a second
// sequencer held outside the state (its predecessor given to the builder directly) on the state's
// real stem.
func TestUpgrade9CapitalEntersEarly(t *testing.T) {
	s := newU9State(t)
	for slot := uint32(1); slot <= 3; slot++ {
		_, err := s.branch(slot, nil, true)
		require.NoError(t, err)
	}
	stem := s.reader().GetStemOutput()
	parentSlot := stem.ID.Slot()
	require.EqualValues(t, 3, parentSlot)

	privKey := testutil.GetTestingPrivateKey(9)
	addr := ledger.SigLockFromED25519PrivateKey(privKey)
	seqID := base.RandomChainID()
	const own = 30_000 * base.PROX

	// a predecessor of the second sequencer, the output of a transaction at ts, with the given
	// capital fields (E1 and E2 both own when none are given)
	pred := func(ts base.LedgerTime, fields ...ledger.SeqCapitalFields) *ledger.OutputWithChainID {
		f := ledger.SeqCapitalFields{E1: own, E2: own}
		if len(fields) > 0 {
			f = fields[0]
		}
		o := ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithAmounts(own).WithLock(addr)
			o.PutConstraint(ledger.NewChainConstraint(seqID, 0, 1, 0, 0, 5, 0).Bytes(), ledger.ConstraintIndexChain)
			o.MustPushConstraint(ledger.NewSequencerConstraint(1).Bytes())
			o.MustPushConstraint(easyfl.InlineDataBytecode(seqdata.New().Bytes()))
			o.MustPushConstraint(ledger.SeqExtensionWithCapitalBytecode(nil, f))
		})
		ret, ok := ledger.AsOutputWithChainID(o, base.MustNewOutputID(base.RandomTransactionID(true, 0, ts), 0))
		require.True(t, ok)
		return &ret
	}
	// builds and validates the second sequencer's transaction at ts on p: a branch on the state's
	// stem at a slot boundary, else a milestone
	build := func(ts base.LedgerTime, p *ledger.OutputWithChainID) (*transaction.Transaction, error) {
		par := txbuilder_seq.Params{
			Timestamp:     ts,
			Predecessor:   p,
			SignatureType: base.SignatureTypeED25519,
			PrivateKey:    privKey,
			PublicKey:     privKey.Public().(ed25519.PublicKey),
			StateReader:   s.reader(),
		}
		if ts.IsSlotBoundary() {
			par.Stem = stem
		}
		txb, err := txbuilder_seq.New(par)
		require.NoError(t, err)
		if !ts.IsSlotBoundary() {
			require.NoError(t, txb.AddEndorsement(base.RandomTransactionID(true, 0, base.T(ts.Slot, 0))))
			txb.SetCoverageDelta(2)
		}
		_, _, err = txb.BytesWithInputLoader()
		require.NoError(t, err)
		return transaction.ParseAndValidate(txb.TxBuilder.Bytes(), txb.LoadInputBytes)
	}
	refused := func(err error, msg string) {
		require.Error(t, err)
		require.NoError(t, util.MustErrorWith(err, msg))
	}
	const r2 = "branch must extend a milestone of the parent slot or later"
	const r1 = "pre-branch consolidation ticks"
	next := parentSlot + 1

	t.Run("R2: a milestone of the parent's slot", func(t *testing.T) {
		tx, err := build(base.T(next, 0), pred(base.T(parentSlot, 50)))
		require.NoError(t, err)
		require.EqualValues(t, own, ledger.LotteryCapital(tx.SequencerOutput().Output))
	})
	t.Run("R2: a milestone before the parent's slot", func(t *testing.T) {
		_, err := build(base.T(next, 0), pred(base.T(parentSlot-1, 50)))
		refused(err, r2)
	})
	t.Run("R2: the chain's own branch", func(t *testing.T) {
		_, err := build(base.T(next, 0), pred(base.T(parentSlot, 0)))
		refused(err, r2)
	})
	t.Run("lottery capital: the smaller of the last two entries", func(t *testing.T) {
		// capital moved in after the earlier entry does not count yet
		tx, err := build(base.T(next, 0), pred(base.T(parentSlot, 50), ledger.SeqCapitalFields{E1: own, E2: own / 3}))
		require.NoError(t, err)
		require.EqualValues(t, own/3, ledger.LotteryCapital(tx.SequencerOutput().Output))
	})
	t.Run("lottery capital: the previous winner sits out", func(t *testing.T) {
		tx, err := build(base.T(next, 0), pred(base.T(parentSlot, 50), ledger.SeqCapitalFields{E1: own, E2: own, Branch: true}))
		require.NoError(t, err)
		require.Zero(t, ledger.LotteryCapital(tx.SequencerOutput().Output))
	})
	t.Run("R1: a zone milestone extending a milestone", func(t *testing.T) {
		_, err := build(base.T(next, 110), pred(base.T(next, 50)))
		require.NoError(t, err)
	})
	t.Run("R1: a zone milestone extending the own branch", func(t *testing.T) {
		_, err := build(base.T(next, 110), pred(base.T(next, 0)))
		refused(err, r1)
	})
	t.Run("R1: a milestone before the zone extending the own branch", func(t *testing.T) {
		_, err := build(base.T(next, 90), pred(base.T(next, 0)))
		require.NoError(t, err)
	})
}

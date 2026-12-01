package tests

import (
	"crypto/ed25519"
	"math"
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
	honest := ledger.NextSeqCapitalFields(&predOut, 3, true, false, 0)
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

// seq2 is a second sequencer held outside the state: its predecessors are given to the builder
// directly, its branches consume the state's real stem.
type seq2 struct {
	t     *testing.T
	s     *u9State
	key   ed25519.PrivateKey
	addr  ledger.SigLock
	id    base.ChainID
	stem  *ledger.OutputWithID
	other ed25519.PrivateKey // another key, for a key change
}

func newSeq2(t *testing.T, s *u9State, keyIdx int) *seq2 {
	key := testutil.GetTestingPrivateKey(keyIdx)
	return &seq2{
		t:     t,
		s:     s,
		key:   key,
		addr:  ledger.SigLockFromED25519PrivateKey(key),
		id:    base.RandomChainID(),
		stem:  s.reader().GetStemOutput(),
		other: testutil.GetTestingPrivateKey(keyIdx + 1000),
	}
}

// pred is a predecessor of the chain, the output of a transaction at ts, holding balance, with the
// given capital fields (E1 and E2 both the balance when none are given).
func (q *seq2) pred(ts base.LedgerTime, balance uint64, fields ...ledger.SeqCapitalFields) *ledger.OutputWithChainID {
	f := ledger.SeqCapitalFields{E1: balance, E2: balance}
	if len(fields) > 0 {
		f = fields[0]
	}
	o := ledger.NewOutput(func(o *ledger.OutputBuilder) {
		o.WithAmounts(int64(balance)).WithLock(q.addr)
		o.PutConstraint(ledger.NewChainConstraint(q.id, 0, 1, 0, 0, 5, 0).Bytes(), ledger.ConstraintIndexChain)
		o.MustPushConstraint(ledger.NewSequencerConstraint(1).Bytes())
		o.MustPushConstraint(easyfl.InlineDataBytecode(seqdata.New().Bytes()))
		o.MustPushConstraint(ledger.SeqExtensionWithCapitalBytecode(nil, f))
	})
	ret, ok := ledger.AsOutputWithChainID(o, base.MustNewOutputID(base.RandomTransactionID(true, 0, ts), 0))
	require.True(q.t, ok)
	return &ret
}

// build builds and validates the chain's transaction at ts on p, a branch on the state's stem at a
// slot boundary, else a milestone; alter changes the built transaction, which is then signed again.
func (q *seq2) build(ts base.LedgerTime, p *ledger.OutputWithChainID, alter ...func(txb *txbuilder_seq.SeqTxBuilder)) (*transaction.Transaction, error) {
	par := txbuilder_seq.Params{
		Timestamp:     ts,
		Predecessor:   p,
		SignatureType: base.SignatureTypeED25519,
		PrivateKey:    q.key,
		PublicKey:     q.key.Public().(ed25519.PublicKey),
		StateReader:   q.s.reader(),
	}
	if ts.IsSlotBoundary() {
		par.Stem = q.stem
	}
	txb, err := txbuilder_seq.New(par)
	require.NoError(q.t, err)
	if !ts.IsSlotBoundary() {
		require.NoError(q.t, txb.AddEndorsement(base.RandomTransactionID(true, 0, base.T(ts.Slot, 0))))
		txb.SetCoverageDelta(2)
	}
	_, _, err = txb.BytesWithInputLoader()
	require.NoError(q.t, err)
	for _, f := range alter {
		f(txb)
		txb.ComputeInputCommitment()
		txb.SignED25519(q.key)
	}
	return transaction.ParseAndValidate(txb.TxBuilder.Bytes(), txb.LoadInputBytes)
}

// draw is U of a branch of this chain at slot on the state's stem: what the ledger reads.
func (q *seq2) draw(slot uint32) uint64 {
	stem, ok := q.stem.Output.StemLock()
	require.True(q.t, ok)
	proof, err := vrf.Prove(q.key, ledger.L(slot).BranchVRFMessage(stem.VRFProof, slot))
	require.NoError(q.t, err)
	u, ok := ledger.BranchDrawFromProof(proof)
	require.True(q.t, ok)
	return u
}

// With the gate on, a branch is valid only when its draw passes the gate of Annex A for its lottery
// capital on the parent's supply and participation, gap empty slots before it: the ledger agrees with
// the Go mirror (ledger.BranchEligibleOn) on every branch, and both outcomes occur. Chains of 2M PROX
// on a 60M supply are eligible in about 40% of slots; each key gives an independent draw. The
// bootstrap chain is exempt.
func TestUpgrade9EligibilityGate(t *testing.T) {
	extraLedgerOptions = []ledger.ParametersOption{ledger.WithProductionBranchGate()}
	reinitTestLedger()
	t.Cleanup(func() {
		extraLedgerOptions = nil
		reinitTestLedger()
	})
	require.False(t, ledger.BranchGateOff)

	s := newU9State(t)
	for slot := uint32(1); slot <= 4; slot++ {
		_, err := s.branch(slot, nil, true)
		require.NoError(t, err, "the bootstrap chain is exempt from the gate, slot %d", slot)
	}
	stem := s.reader().GetStemOutput()
	parentSlot := stem.ID.Slot()
	sl, _ := stem.Output.StemLock()
	t.Logf("parent supply %d, total coverage %d, participation %.2f", sl.TotalSupply, sl.TotalCoverage, float64(sl.TotalCoverage)/float64(2*sl.TotalSupply))

	const balance = 2_000_000 * base.PROX
	var eligible, refused int
	for i := 0; i < 24; i++ {
		q := newSeq2(t, s, 100+i)
		for _, gap := range []uint32{0, 1} {
			slot := parentSlot + 1 + gap
			p := q.pred(base.T(parentSlot, 50), balance)
			want := ledger.BranchEligibleOn(q.draw(slot), p, stem, slot, math.MaxUint64)
			_, err := q.build(base.T(slot, 0), p)
			if want {
				require.NoError(t, err, "key %d, gap %d", i, gap)
				eligible++
				continue
			}
			require.Error(t, err, "key %d, gap %d", i, gap)
			require.NoError(t, util.MustErrorWith(err, "branch not eligible in this slot"))
			refused++
		}
	}
	require.Positive(t, eligible)
	require.Positive(t, refused)
	t.Logf("eligible %d, refused %d of 48 branches", eligible, refused)
}

// R2: a branch of any chain but the bootstrap one extends a milestone, not a branch, of the parent
// branch's slot or later. R1: a milestone in the pre-branch zone (after tick 102) does not extend the
// sequencer's own branch. The branch records its lottery capital as E2: the smallest of the
// predecessor's two entries and its weight now, 0 for the previous winner. An output moved to another
// key carries zeros.
func TestUpgrade9CapitalEntersEarly(t *testing.T) {
	s := newU9State(t)
	for slot := uint32(1); slot <= 3; slot++ {
		_, err := s.branch(slot, nil, true)
		require.NoError(t, err)
	}
	q := newSeq2(t, s, 9)
	parentSlot := q.stem.ID.Slot()
	require.EqualValues(t, 3, parentSlot)
	const own = 30_000 * base.PROX

	refused := func(err error, msg string) {
		require.Error(t, err)
		require.NoError(t, util.MustErrorWith(err, msg))
	}
	const r2 = "branch must extend a milestone of the parent slot or later"
	const r1 = "pre-branch consolidation ticks"
	next := parentSlot + 1
	capitalOf := func(tx *transaction.Transaction) uint64 { return ledger.LotteryCapital(tx.SequencerOutput().Output) }

	t.Run("R2: a milestone of the parent's slot", func(t *testing.T) {
		tx, err := q.build(base.T(next, 0), q.pred(base.T(parentSlot, 50), own))
		require.NoError(t, err)
		require.EqualValues(t, own, capitalOf(tx))
	})
	t.Run("R2: a milestone before the parent's slot", func(t *testing.T) {
		_, err := q.build(base.T(next, 0), q.pred(base.T(parentSlot-1, 50), own))
		refused(err, r2)
	})
	t.Run("R2: the chain's own branch", func(t *testing.T) {
		_, err := q.build(base.T(next, 0), q.pred(base.T(parentSlot, 0), own))
		refused(err, r2)
	})
	t.Run("lottery capital: the smaller of the last two entries", func(t *testing.T) {
		// capital moved in after the earlier entry does not count yet
		tx, err := q.build(base.T(next, 0), q.pred(base.T(parentSlot, 50), own, ledger.SeqCapitalFields{E1: own, E2: own / 3}))
		require.NoError(t, err)
		require.EqualValues(t, own/3, capitalOf(tx))
	})
	t.Run("lottery capital: no more than the chain holds now", func(t *testing.T) {
		// capital that left the chain during the slot counts at once
		tx, err := q.build(base.T(next, 0), q.pred(base.T(parentSlot, 50), own, ledger.SeqCapitalFields{E1: 2 * own, E2: 2 * own}))
		require.NoError(t, err)
		require.EqualValues(t, own, capitalOf(tx))
	})
	t.Run("lottery capital: the previous winner sits out", func(t *testing.T) {
		tx, err := q.build(base.T(next, 0), q.pred(base.T(parentSlot, 50), own, ledger.SeqCapitalFields{E1: own, E2: own, Branch: true}))
		require.NoError(t, err)
		require.Zero(t, capitalOf(tx))
	})
	t.Run("R1: a zone milestone extending a milestone", func(t *testing.T) {
		_, err := q.build(base.T(next, 110), q.pred(base.T(next, 50), own))
		require.NoError(t, err)
	})
	t.Run("R1: a zone milestone extending the own branch", func(t *testing.T) {
		_, err := q.build(base.T(next, 110), q.pred(base.T(next, 0), own))
		refused(err, r1)
	})
	t.Run("R1: a milestone before the zone extending the own branch", func(t *testing.T) {
		_, err := q.build(base.T(next, 90), q.pred(base.T(next, 0), own))
		require.NoError(t, err)
	})

	// a key change, allowed in a slot divisible by 60: the output moved to another key carries zeros
	const window = 60
	moveKey := func(fields ledger.SeqCapitalFields) func(txb *txbuilder_seq.SeqTxBuilder) {
		return func(txb *txbuilder_seq.SeqTxBuilder) {
			o, idx := seqOutputOf(t, txb)
			txb.TxData.OutputBytes[idx] = o.Clone(func(b *ledger.OutputBuilder) {
				b.PutLock(ledger.SigLockFromED25519PrivateKey(q.other))
				b.PutConstraint(ledger.SeqExtensionWithCapitalBytecode(nil, fields), ledger.SeqExtensionFixedIndex)
			}).Bytes()
		}
	}
	t.Run("key change: zeros", func(t *testing.T) {
		_, err := q.build(base.T(window, 60), q.pred(base.T(window, 50), own), moveKey(ledger.SeqCapitalFields{}))
		require.NoError(t, err)
	})
	t.Run("key change: the fields carried over", func(t *testing.T) {
		_, err := q.build(base.T(window, 60), q.pred(base.T(window, 50), own), moveKey(ledger.SeqCapitalFields{E1: own, E2: own}))
		refused(err, "wrong capital fields")
	})
}

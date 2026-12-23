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
// Every sequencer output carries the capital fields, and a branch its lottery capital in element 0.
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

	// the genesis output carries no capital fields, so the first branch starts M1 at what the chain
	// holds (the smaller of the predecessor and the new output) and M0 at 0; its lottery capital is 0
	f, ok := ledger.SeqCapitalFieldsOf(out)
	require.True(t, ok)
	require.Equal(t, ledger.SeqCapitalFields{M1: predInflatable}, f)
	require.Zero(t, ledger.LotteryCapital(out))
	_, err = s.branch(2, nil, true)
	require.NoError(t, err)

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

	// capital fields and lottery capital of the branch at slot 3, as the honest builder writes them
	honestTx, err := s.branch(3, nil, false)
	require.NoError(t, err)
	honest, _ := ledger.SeqCapitalFieldsOf(honestTx.SequencerOutput().Output)
	lottery := ledger.LotteryCapital(honestTx.SequencerOutput().Output)
	for _, c := range []struct {
		name  string
		elem0 []byte
		f     ledger.SeqCapitalFields
		msg   string
	}{
		{"M1 one mote off", ledger.LotteryCapitalBytes(lottery), ledger.SeqCapitalFields{M1: honest.M1 + 1, M0: honest.M0}, "wrong capital fields"},
		{"M0 one mote off", ledger.LotteryCapitalBytes(lottery), ledger.SeqCapitalFields{M1: honest.M1, M0: honest.M0 + 1}, "wrong capital fields"},
		{"lottery capital one mote off", ledger.LotteryCapitalBytes(lottery + 1), honest, "wrong lottery capital"},
		{"no lottery capital on a branch", nil, honest, "wrong lottery capital"},
	} {
		refused("capital fields: "+c.name, c.msg, func(txb *txbuilder_seq.SeqTxBuilder) {
			withExtension(t, txb, ledger.SeqExtensionWithCapitalBytecode(c.elem0, c.f, ledger.SeqVRFKeyOf(honestTx.SequencerOutput().Output), nil))
		})
	}
	// a branch's stemLock reads the VRF key first, so the missing element refuses it there
	refused("an extension without the capital fields", "index is out of range", func(txb *txbuilder_seq.SeqTxBuilder) {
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
	vrf   ed25519.PrivateKey // the chain's VRF key when not its controller key
}

// vrfKey is the private key the chain's branches prove their VRF with.
func (q *seq2) vrfKey() ed25519.PrivateKey {
	if q.vrf != nil {
		return q.vrf
	}
	return q.key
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
// given capital fields (M1 and M0 both the balance when none are given).
func (q *seq2) pred(ts base.LedgerTime, balance uint64, fields ...ledger.SeqCapitalFields) *ledger.OutputWithChainID {
	f := ledger.SeqCapitalFields{M1: balance, M0: balance}
	if len(fields) > 0 {
		f = fields[0]
	}
	o := ledger.NewOutput(func(o *ledger.OutputBuilder) {
		o.WithAmounts(int64(balance)).WithLock(q.addr)
		o.PutConstraint(ledger.NewChainConstraint(q.id, 0, 1, 0, 0, 5, 0).Bytes(), ledger.ConstraintIndexChain)
		o.MustPushConstraint(ledger.NewSequencerConstraint(1).Bytes())
		o.MustPushConstraint(easyfl.InlineDataBytecode(seqdata.New().Bytes()))
		o.MustPushConstraint(ledger.SeqExtensionWithCapitalBytecode(nil, f, q.vrfKey().Public().(ed25519.PublicKey), nil))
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
		VRFPrivateKey: q.vrf,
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
	proof, err := vrf.Prove(q.vrfKey(), ledger.L(slot).BranchVRFMessage(stem.VRFProof, slot))
	require.NoError(q.t, err)
	u, ok := ledger.BranchDrawFromProof(proof)
	require.True(q.t, ok)
	return u
}

// With the gate on, a branch is valid only when its draw passes the gate of Annex A for its lottery
// capital on the parent's supply and participation, gap empty slots before it: the ledger agrees with
// the Go mirror (ledger.BranchEligibleOn) on every branch, and both outcomes occur. Chains of 2M PROX
// on a 60M supply are eligible in about 40% of slots; each key gives an independent draw. The
// bootstrap chain is exempt. Folded into the genesis, the gate applies from slot 60, one period on.
func TestUpgrade9EligibilityGate(t *testing.T) {
	extraLedgerOptions = []ledger.ParametersOption{ledger.WithProductionBranchGate()}
	reinitTestLedger()
	t.Cleanup(func() {
		extraLedgerOptions = nil
		reinitTestLedger()
	})
	require.False(t, ledger.BranchGateOff)

	s := newU9State(t)
	for slot := uint32(1); slot <= ledger.LotteryStartOffset+1; slot++ {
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
			// the formula alone, which decides the sequencer's closing milestone: the same answer for any
			// chain, the bootstrap chain included, which the exemption lets branch whatever its draw
			asBootstrap := *p
			asBootstrap.ChainID = base.BoostrapSequencerID
			require.True(t, ledger.BranchEligibleOn(q.draw(slot), &asBootstrap, stem, slot, math.MaxUint64))
			for _, c := range []*ledger.OutputWithChainID{p, &asBootstrap} {
				passes, fullStrength := ledger.BranchGateOn(q.draw(slot), c, stem, slot, math.MaxUint64)
				require.Equal(t, want, passes)
				// an empty slot loosens the gate
				require.Equal(t, gap == 0, fullStrength)
			}
			// after four empty slots no draw fails: the gate is off
			passes, fullStrength := ledger.BranchGateOn(math.MaxUint64, p, stem, parentSlot+5, math.MaxUint64)
			require.True(t, passes && !fullStrength)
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
// sequencer's own branch. The branch records its lottery capital in element 0: within the
// predecessor's period, the smaller of its M0 and its weight now. An output changing its VRF key, in
// the first slot of a period only, restarts its running minima: M1 at what it holds, M0 at 0. A
// change of controller, the holder of the output's lock, is allowed in any slot and restarts nothing.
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
	t.Run("lottery capital: the least held since the start of the previous period", func(t *testing.T) {
		// capital moved in during the current or the previous period does not count yet
		tx, err := q.build(base.T(next, 0), q.pred(base.T(parentSlot, 50), own, ledger.SeqCapitalFields{M1: own, M0: own / 3}))
		require.NoError(t, err)
		require.EqualValues(t, own/3, capitalOf(tx))
	})
	t.Run("lottery capital: no more than the chain holds now", func(t *testing.T) {
		// capital that left the chain during the slot counts at once
		tx, err := q.build(base.T(next, 0), q.pred(base.T(parentSlot, 50), own, ledger.SeqCapitalFields{M1: 2 * own, M0: 2 * own}))
		require.NoError(t, err)
		require.EqualValues(t, own, capitalOf(tx))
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

	// a VRF key change, allowed in a slot divisible by 60 and only to the signer's key, restarts the
	// running minima: M1 at what the chain holds (no inflation within the slot), M0 at 0. Another
	// controller changes nothing. A change is made from a predecessor carrying another key, as after
	// a controller change.
	const window = 60
	otherVRF := q.other.Public().(ed25519.PublicKey)
	predOtherVRF := func(ts base.LedgerTime) *ledger.OutputWithChainID {
		q.vrf = q.other
		defer func() { q.vrf = nil }()
		return q.pred(ts, own)
	}
	const keyRule = "VRF key must be kept or set to the signers key in the first slot of a period"
	alterOutput := func(lock ed25519.PrivateKey, vrfKey ed25519.PublicKey, fields ledger.SeqCapitalFields) func(txb *txbuilder_seq.SeqTxBuilder) {
		return func(txb *txbuilder_seq.SeqTxBuilder) {
			o, idx := seqOutputOf(t, txb)
			txb.TxData.OutputBytes[idx] = o.Clone(func(b *ledger.OutputBuilder) {
				b.PutLock(ledger.SigLockFromED25519PrivateKey(lock))
				b.PutConstraint(ledger.SeqExtensionWithCapitalBytecode(nil, fields, vrfKey, nil), ledger.SeqExtensionFixedIndex)
			}).Bytes()
		}
	}
	ownVRF := q.key.Public().(ed25519.PublicKey)
	kept := ledger.SeqCapitalFields{M1: own, M0: own}
	reset := ledger.SeqCapitalFields{M1: own}
	t.Run("VRF key change: M1 restarted, M0 zero", func(t *testing.T) {
		_, err := q.build(base.T(window, 60), predOtherVRF(base.T(window, 50)), alterOutput(q.key, ownVRF, reset))
		require.NoError(t, err)
	})
	t.Run("VRF key change: the fields carried over", func(t *testing.T) {
		_, err := q.build(base.T(window, 60), predOtherVRF(base.T(window, 50)), alterOutput(q.key, ownVRF, kept))
		refused(err, "wrong capital fields")
	})
	t.Run("VRF key change: zeros", func(t *testing.T) {
		_, err := q.build(base.T(window, 60), predOtherVRF(base.T(window, 50)), alterOutput(q.key, ownVRF, ledger.SeqCapitalFields{}))
		refused(err, "wrong capital fields")
	})
	t.Run("VRF key change outside the first slot of a period", func(t *testing.T) {
		_, err := q.build(base.T(window+10, 60), predOtherVRF(base.T(window+10, 50)), alterOutput(q.key, ownVRF, reset))
		refused(err, keyRule)
	})
	t.Run("VRF key change to a key other than the signer's", func(t *testing.T) {
		_, err := q.build(base.T(window, 60), q.pred(base.T(window, 50), own), alterOutput(q.key, otherVRF, reset))
		refused(err, keyRule)
	})
	t.Run("controller change in any slot: the fields kept", func(t *testing.T) {
		_, err := q.build(base.T(window+10, 60), q.pred(base.T(window+10, 50), own), alterOutput(q.other, ownVRF, kept))
		require.NoError(t, err)
	})
	t.Run("controller change: no restart", func(t *testing.T) {
		_, err := q.build(base.T(window+10, 60), q.pred(base.T(window+10, 50), own), alterOutput(q.other, ownVRF, reset))
		refused(err, "wrong capital fields")
	})
	t.Run("controller and VRF key change together: refused, the signer is the old controller", func(t *testing.T) {
		_, err := q.build(base.T(window, 60), q.pred(base.T(window, 50), own), alterOutput(q.other, otherVRF, reset))
		refused(err, keyRule)
	})
	t.Run("after a predecessor from before the upgrade: the signer's key", func(t *testing.T) {
		// the test ledger folds upgrade 9 at genesis, so the Go rule is checked with a later
		// activation slot: whatever key the predecessor carries, unchecked, the signer's is kept
		p := q.pred(base.T(window+10, 50), own, kept)
		require.Equal(t, otherVRF, ledger.NextSeqVRFKey(p, otherVRF, window+11, window+20))
		require.Equal(t, ownVRF, ledger.NextSeqVRFKey(p, otherVRF, window+11, 0))
		// in the first slot of a period the key moves to the signer's
		require.Equal(t, otherVRF, ledger.NextSeqVRFKey(p, otherVRF, 2*window, 0))
		require.False(t, ledger.IsSeqVRFKeyChange(p, otherVRF, window+20))
	})
}

// The VRF key (element 3 of the extension tuple) is what a branch proves its VRF under, not the
// signer's key, so a chain can change its controller and keep its draws: a branch signed by a new
// controller and proved by the chain's VRF key is valid in any slot, and a proof by the signer under
// another VRF key is refused. In the first slot of a period the key moves to the signer's, and a
// branch doing so records no lottery capital: its new key's draw is known a slot ahead, so it must
// not weigh at once.
func TestUpgrade9VRFKeyOnBranches(t *testing.T) {
	s := newU9State(t)
	for slot := uint32(1); slot < ledger.CapitalPeriodSlots; slot++ {
		_, err := s.branch(slot, nil, true)
		require.NoError(t, err)
	}
	const own = 30_000 * base.PROX
	window := uint32(ledger.CapitalPeriodSlots)
	parent := window - 1
	capitalOf := func(tx *transaction.Transaction) uint64 { return ledger.LotteryCapital(tx.SequencerOutput().Output) }
	refused := func(err error, msg string) {
		require.Error(t, err)
		require.NoError(t, util.MustErrorWith(err, msg))
	}
	// a predecessor carrying another VRF key than its controller's, as after a controller change
	predOtherVRF := func(q *seq2, ts base.LedgerTime) *ledger.OutputWithChainID {
		q.vrf = q.other
		defer func() { q.vrf = nil }()
		return q.pred(ts, own)
	}

	t.Run("a branch moving its VRF key to the signer's records no lottery capital", func(t *testing.T) {
		q := newSeq2(t, s, 21)
		pred := predOtherVRF(q, base.T(parent, 50))
		tx, err := q.build(base.T(window, 0), pred)
		require.NoError(t, err)
		require.Zero(t, capitalOf(tx))
		require.Equal(t, q.key.Public().(ed25519.PublicKey), ledger.SeqVRFKeyOf(tx.SequencerOutput().Output))

		_, err = q.build(base.T(window, 0), pred, func(txb *txbuilder_seq.SeqTxBuilder) {
			o, _ := seqOutputOf(t, txb)
			f, _ := ledger.SeqCapitalFieldsOf(o)
			withExtension(t, txb, ledger.SeqExtensionWithCapitalBytecode(ledger.LotteryCapitalBytes(own), f, ledger.SeqVRFKeyOf(o), nil))
		})
		refused(err, "wrong lottery capital")
	})

	// the next branches are in an ordinary slot, where the chain's VRF key is kept
	_, err := s.branch(window, nil, true)
	require.NoError(t, err)
	t.Run("the signer's proof under another VRF key", func(t *testing.T) {
		q := newSeq2(t, s, 23)
		_, err := q.build(base.T(window+1, 0), predOtherVRF(q, base.T(window, 50)))
		refused(err, "VRF proof check failed")
	})
	t.Run("a branch signed by a new controller, proved by the chain's VRF key", func(t *testing.T) {
		old := newSeq2(t, s, 25)
		q := newSeq2(t, s, 27)
		q.vrf = old.key // the controller is key 27, the chain's VRF key that of key 25, which proves
		q.id = old.id
		tx, err := q.build(base.T(window+1, 0), q.pred(base.T(window, 50), own))
		require.NoError(t, err)
		require.EqualValues(t, own, capitalOf(tx), "a controller change keeps the lottery capital")
		require.Equal(t, old.key.Public().(ed25519.PublicKey), ledger.SeqVRFKeyOf(tx.SequencerOutput().Output))
	})
}

// The running minima of the capital fields advance by the number of 60-slot periods started since
// the chain predecessor: within its period both are kept (each lowered to what the chain holds now),
// one period on M1 moves into M0, two or more periods on both restart at what the chain holds. The
// builder writes exactly what the ledger requires, and the ledger refuses one mote off. Milestones,
// so the cases are free of the branch rules.
func TestUpgrade9CapitalFieldsByPeriod(t *testing.T) {
	s := newU9State(t)
	_, err := s.branch(1, nil, true)
	require.NoError(t, err)
	q := newSeq2(t, s, 11)
	const own = 30_000 * base.PROX
	predFields := ledger.SeqCapitalFields{M1: own / 2, M0: own / 3}
	pred := func() *ledger.OutputWithChainID { return q.pred(base.T(70, 50), own, predFields) }

	for _, c := range []struct {
		name string
		ts   base.LedgerTime
		want ledger.SeqCapitalFields
	}{
		{"same slot: both kept", base.T(70, 60), predFields},
		{"same period: both kept", base.T(110, 10), predFields},
		{"next period: M1 into M0, M1 restarted", base.T(125, 10), ledger.SeqCapitalFields{M1: own, M0: own / 2}},
		{"two periods on: both restarted", base.T(190, 10), ledger.SeqCapitalFields{M1: own, M0: own}},
	} {
		t.Run(c.name, func(t *testing.T) {
			tx, err := q.build(c.ts, pred())
			require.NoError(t, err)
			f, ok := ledger.SeqCapitalFieldsOf(tx.SequencerOutput().Output)
			require.True(t, ok)
			require.Equal(t, c.want, f)
			require.Zero(t, ledger.LotteryCapital(tx.SequencerOutput().Output), "a milestone carries no lottery capital")

			_, err = q.build(c.ts, pred(), func(txb *txbuilder_seq.SeqTxBuilder) {
				withExtension(t, txb, ledger.SeqExtensionWithCapitalBytecode(nil, ledger.SeqCapitalFields{M1: c.want.M1, M0: c.want.M0 + 1}, q.key.Public().(ed25519.PublicKey), nil))
			})
			require.Error(t, err)
			require.NoError(t, util.MustErrorWith(err, "wrong capital fields"))
		})
	}
	t.Run("capital leaving lowers both at once", func(t *testing.T) {
		p := q.pred(base.T(70, 50), own, ledger.SeqCapitalFields{M1: own, M0: own})
		tx, err := q.build(base.T(70, 60), p, func(txb *txbuilder_seq.SeqTxBuilder) {
			// the milestone's output keeps a third of the chain's balance, the rest to a plain output
			o, idx := seqOutputOf(t, txb)
			left := o.TokenBalance() / 3
			txb.TxData.OutputBytes[idx] = o.Clone(func(b *ledger.OutputBuilder) {
				b.PutAmounts(int64(left), int64(o.Inflation()))
				b.PutConstraint(ledger.SeqExtensionWithCapitalBytecode(nil, ledger.SeqCapitalFields{M1: left, M0: left}, ledger.SeqVRFKeyOf(o), nil), ledger.SeqExtensionFixedIndex)
			}).Bytes()
			txb.TxData.OutputBytes = append(txb.TxData.OutputBytes, ledger.NewOutput(func(b *ledger.OutputBuilder) {
				b.WithAmounts(int64(o.TokenBalance() - left)).WithLock(q.addr)
			}).Bytes())
		})
		require.NoError(t, err)
		f, _ := ledger.SeqCapitalFieldsOf(tx.SequencerOutput().Output)
		require.Equal(t, ledger.SeqCapitalFields{M1: own / 3, M0: own / 3}, f)
	})
}

// A branch's lottery capital, element 0 of its sequencer output, is the least its chain held since the
// start of the period before the branch's: with the predecessor in the branch's period, its M0; one
// period earlier, its M1; earlier still, what it holds now. Always no more than the predecessor's
// weight now.
func TestUpgrade9LotteryCapitalAcrossPeriods(t *testing.T) {
	s := newU9State(t)
	for slot := uint32(1); slot < ledger.CapitalPeriodSlots; slot++ {
		_, err := s.branch(slot, nil, true)
		require.NoError(t, err)
	}
	q := newSeq2(t, s, 13)
	parentSlot := q.stem.ID.Slot()
	require.EqualValues(t, ledger.CapitalPeriodSlots-1, parentSlot)
	const own = 30_000 * base.PROX
	fields := ledger.SeqCapitalFields{M1: own / 2, M0: own / 3}
	capitalOf := func(tx *transaction.Transaction) uint64 { return ledger.LotteryCapital(tx.SequencerOutput().Output) }

	for _, c := range []struct {
		name string
		slot uint32
		want uint64
	}{
		{"next period: the predecessor's M1", parentSlot + 1, own / 2},
		{"two periods on: what the chain holds", parentSlot + 1 + ledger.CapitalPeriodSlots, own},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := q.pred(base.T(parentSlot, 50), own, fields)
			require.EqualValues(t, c.want, ledger.NextLotteryCapital(p, c.slot, 0))
			tx, err := q.build(base.T(c.slot, 0), p)
			require.NoError(t, err)
			require.EqualValues(t, c.want, capitalOf(tx))
		})
	}
}

package tests

import (
	"crypto/ed25519"
	"math"
	"testing"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util"
	"github.com/stretchr/testify/require"
)

// Tests of the shared part of a branch's score (kb/dag_semantics.md, shared part of a branch's
// delta): from the activation slot a branch's delta counts in its score only over the transactions
// that chains holding, together, more than half of what the parent branch consolidated took in. Each
// test starts sharedChains sequencer chains of equal capital; parent branch P consolidates one move of
// every chain, so each holds about a fifth of P's coverage delta and any two chains stay below one
// half. In P's slot every chain makes a first move on P; what follows differs per
// test, and the competing branches of the next slot are scored with the rule on and off.

const sharedChains = 5

type sharedScoreData struct {
	*longConflictTestData
	parent *transaction.Transaction
	// first moves of P's slot, one per chain, and the moves before them, whose outputs are in P's state
	first, before []*transaction.Transaction
}

// withSharedScore switches the shared part on from slot 0, or off, for the duration of a test.
func withSharedScore(on bool) func() {
	saved := attacher.SharedScoreActivationSlot
	attacher.SharedScoreActivationSlot = math.MaxUint32
	if on {
		attacher.SharedScoreActivationSlot = 0
	}
	return func() { attacher.SharedScoreActivationSlot = saved }
}

// startShared builds parent branch P with every chain's capital in its state, and the first moves of
// P's slot: chain 0 extends P's own output, the others their outputs in P's state, endorsing P. P is
// two slots after the distribution branch, whose bootstrap chain, holding most of the supply, makes no
// move in between and so is not active in P's state.
func startShared(t *testing.T) *sharedScoreData {
	td := initLongConflictTestData(t, sharedChains, sharedChains, 0)
	td.makeSeqBeginnings(false)
	td.txBytesAttach()
	begin := make([]*transaction.Transaction, sharedChains)
	for i := range begin {
		begin[i] = td.seqChain[i][0]
	}
	td.storeTransactions(begin...)
	d := &sharedScoreData{longConflictTestData: td}

	// one round per slot: every chain moves on the previous branch, chain 0 collects them and cuts the
	// next branch
	prev := td.distributionBranchTx
	round := begin
	for r := 0; r < 2; r++ {
		collect := d.milestone(round[0], round[1:]...)
		td.storeTransactions(collect)
		br := td.makeBranch(collect.SequencerOutput().MustAsChainOutput(), prev)
		td.storeTransactions(br)
		attachGood(t, td, br)
		prev = br
		// the moves of P's previous slot: P takes them in, and chains 1-4 keep their outputs in P's state
		d.before = round
		round = d.movesOn(br, round)
	}
	d.parent = prev
	d.first = round

	// the reference of the shared part is what P consolidated: the five chains' moves, not the
	// bootstrap chain's capital, which stays put
	bd := td.wrk.Branches().Get(d.parent.ID())
	require.NotNil(t, bd)
	t.Logf("reference D = P's coverage delta %s", util.Th(bd.CoverageDelta))
	var chains uint64
	for _, tx := range round {
		o := tx.SequencerOutput()
		chains += ledger.Coverage(o.Output, o.ID, tx.Timestamp())
	}
	require.Less(t, bd.CoverageDelta, 2*chains, "the bootstrap chain is not in D")
	return d
}

// movesOn makes every chain's first move on branch br from its previous move: chain 0, whose output
// br extends, continues from br; the others endorse it.
func (d *sharedScoreData) movesOn(br *transaction.Transaction, prev []*transaction.Transaction) []*transaction.Transaction {
	ret := make([]*transaction.Transaction, len(prev))
	ret[0] = d.milestoneOn(br.SequencerOutput().MustAsChainOutput())
	for i := 1; i < len(prev); i++ {
		ret[i] = d.milestoneOn(prev[i].SequencerOutput().MustAsChainOutput(), br.ID())
	}
	d.storeTransactions(ret...)
	return ret
}

// milestone extends the chain of pred and endorses the others.
func (d *sharedScoreData) milestone(pred *transaction.Transaction, endorse ...*transaction.Transaction) *transaction.Transaction {
	ids := make([]base.TransactionID, len(endorse))
	for i, tx := range endorse {
		ids[i] = tx.ID()
	}
	return d.milestoneOn(pred.SequencerOutput().MustAsChainOutput(), ids...)
}

// milestoneOn extends a chain output, endorsing the given transactions, at the sequencer pace after
// all of them, with optional extra inputs.
func (d *sharedScoreData) milestoneOn(extend *ledger.OutputWithChainID, endorse ...base.TransactionID) *transaction.Transaction {
	return d.milestoneWith(extend, nil, endorse...)
}

func (d *sharedScoreData) milestoneWith(extend *ledger.OutputWithChainID, extra []*ledger.OutputWithID, endorse ...base.TransactionID) *transaction.Transaction {
	return d.milestoneAt(base.LedgerTime{}, extend, extra, endorse...)
}

// milestoneAt is milestoneWith stamped not before the given time.
func (d *sharedScoreData) milestoneAt(notBefore base.LedgerTime, extend *ledger.OutputWithChainID, extra []*ledger.OutputWithID, endorse ...base.TransactionID) *transaction.Transaction {
	ts := extend.Timestamp()
	for _, id := range endorse {
		ts = base.MaximumTime(ts, id.Timestamp())
	}
	for _, o := range extra {
		ts = base.MaximumTime(ts, o.Timestamp())
	}
	ts = base.MaximumTime(notBeforePostBranch(ts.AddTicks(int(ledger.L(0).TransactionPaceSequencer))), notBefore)
	txBytes, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
		SeqName:          "seq",
		ChainInput:       extend,
		AdditionalInputs: extra,
		Timestamp:        ts,
		Endorsements:     endorse,
		SignatureType:    base.SignatureTypeED25519,
		PrivateKey:       d.privKeyAux,
		PublicKey:        d.privKeyAux.Public().(ed25519.PublicKey),
	})
	require.NoError(d.t, err)
	tx, err := transaction.ParseWithPartialValidation(txBytes)
	require.NoError(d.t, err)
	return tx
}

// consolidate makes, for each listed chain, a milestone extending its first move and endorsing the
// first moves of the other listed chains: the public content of the slot, taken in by every one of
// them.
func (d *sharedScoreData) consolidate(chains ...int) map[int]*transaction.Transaction {
	ret := make(map[int]*transaction.Transaction)
	for _, i := range chains {
		var endorse []*transaction.Transaction
		for _, j := range chains {
			if j != i {
				endorse = append(endorse, d.first[j])
			}
		}
		ret[i] = d.milestone(d.first[i], endorse...)
		d.storeTransactions(ret[i])
	}
	return ret
}

// branchScore makes the branch of P's next slot extending the milestone, attaches it and returns
// its classical coverage and its score.
func (d *sharedScoreData) branchScore(tip *transaction.Transaction) (coverage, score uint64) {
	d.storeTransactions(tip)
	br := d.makeBranch(tip.SequencerOutput().MustAsChainOutput(), d.parent)
	require.EqualValues(d.t, d.parent.Slot()+1, br.Slot())
	d.storeTransactions(br)
	vid := attachGood(d.t, d.longConflictTestData, br)
	s := vid.GetScoreP()
	require.NotNil(d.t, s)
	return vid.GetLedgerCoverage(), *s
}

// hiddenChain: chains 0-3 consolidate their first moves among themselves; chain 4 keeps its first
// move to itself and its final milestone takes in everyone's consolidation. The hider's branch holds
// strictly more capital than the honest issuer's (chain 0's final, taking in the others'
// consolidation). Its extra content is held by chain 4 alone, a fifth of the active capital.
func hiddenChain(t *testing.T) (covHider, scoreHider, covHonest, scoreHonest uint64) {
	d := startShared(t)
	defer d.stopAndWait()
	g := d.consolidate(0, 1, 2, 3)
	hider := d.milestone(d.first[4], g[0], g[1], g[2], g[3])
	honest := d.milestone(g[0], g[1], g[2], g[3])
	covHider, scoreHider = d.branchScore(hider)
	covHonest, scoreHonest = d.branchScore(honest)
	return
}

// TestSharedScoreHiddenChain is the withholding case and the activation: before the activation slot
// the hider's branch scores higher, by its own capital; from it the two branches score the same, and
// the tie-break decides.
func TestSharedScoreHiddenChain(t *testing.T) {
	t.Run("before activation", func(t *testing.T) {
		defer reinitTestLedgerNoCoverageMonotonicity()()
		defer withSharedScore(false)()
		covH, scoreH, covC, scoreC := hiddenChain(t)
		t.Logf("hider: coverage %s score %s; honest: coverage %s score %s", util.Th(covH), util.Th(scoreH), util.Th(covC), util.Th(scoreC))
		require.Greater(t, covH, covC)
		require.Greater(t, scoreH, scoreC, "the hidden capital wins the branch")
	})
	t.Run("from activation", func(t *testing.T) {
		defer reinitTestLedgerNoCoverageMonotonicity()()
		defer withSharedScore(true)()
		covH, scoreH, covC, scoreC := hiddenChain(t)
		t.Logf("hider: coverage %s score %s; honest: coverage %s score %s", util.Th(covH), util.Th(scoreH), util.Th(covC), util.Th(scoreC))
		require.Greater(t, covH, covC, "classical coverage is untouched")
		require.EqualValues(t, scoreC, scoreH, "the hidden capital adds nothing")
	})
}

// TestSharedScoreHiddenSisterChain: chains 3 and 4 act together, two fifths of the active capital.
// Chain 3 takes part in the public consolidation; chain 4 hides its first move, and chain 3's final
// milestone takes it in together with the others' consolidation. The hidden move is held by both
// attacking chains and still by less than half of the active capital.
func TestSharedScoreHiddenSisterChain(t *testing.T) {
	defer reinitTestLedgerNoCoverageMonotonicity()()
	defer withSharedScore(true)()
	d := startShared(t)
	defer d.stopAndWait()
	g := d.consolidate(0, 1, 2, 3)
	hider := d.milestone(g[3], g[0], g[1], g[2], d.first[4])
	honest := d.milestone(g[0], g[1], g[2], g[3])
	covH, scoreH := d.branchScore(hider)
	covC, scoreC := d.branchScore(honest)
	t.Logf("hider: coverage %s score %s; honest: coverage %s score %s", util.Th(covH), util.Th(scoreH), util.Th(covC), util.Th(scoreC))
	require.Greater(t, covH, covC)
	require.EqualValues(t, scoreC, scoreH)
}

// TestSharedScorePrivatePayment: content published on time that nobody else takes in. All five
// chains consolidate; the issuer's final milestone also consumes a payment to its chain that no other
// milestone holds. The payment is classical coverage of the issuer's branch only, and not shared.
func TestSharedScorePrivatePayment(t *testing.T) {
	defer reinitTestLedgerNoCoverageMonotonicity()()
	defer withSharedScore(true)()
	d := startShared(t)
	defer d.stopAndWait()
	g := d.consolidate(0, 1, 2, 3, 4)

	pay := d.spendToChain(d.conflictingOutputs[0], d.chainOrigins[4].ChainID)
	d.storeTransactions(pay)
	private := d.milestoneWith(g[4].SequencerOutput().MustAsChainOutput(), []*ledger.OutputWithID{pay.MustProducedOutputWithIDAt(1)},
		g[0].ID(), g[1].ID(), g[2].ID(), g[3].ID())
	honest := d.milestone(g[0], g[1], g[2], g[3], g[4])
	covP, scoreP := d.branchScore(private)
	covC, scoreC := d.branchScore(honest)
	t.Logf("private: coverage %s score %s; honest: coverage %s score %s", util.Th(covP), util.Th(scoreP), util.Th(covC), util.Th(scoreC))
	require.Greater(t, covP, covC)
	require.EqualValues(t, scoreC, scoreP)
}

// TestSharedScoreTwoBranchesForkedChain: chain 0 forks in the slot's last move, two final milestones
// on its consolidation taking in the same consolidation of the others (two transactions, endorsements
// listed in another order), and cuts a branch from each; chain 1 cuts a third. Each cone holds one
// line of every chain, and the shared part is the same public content in all three, so they score the
// same: a second branch or a fork gains nothing.
func TestSharedScoreTwoBranchesForkedChain(t *testing.T) {
	defer reinitTestLedgerNoCoverageMonotonicity()()
	defer withSharedScore(true)()
	d := startShared(t)
	defer d.stopAndWait()
	g := d.consolidate(0, 1, 2, 3, 4)
	a := d.milestone(g[0], g[1], g[2], g[3], g[4])
	b := d.milestone(g[0], g[4], g[3], g[2], g[1])
	require.NotEqual(t, a.ID(), b.ID())
	c := d.milestone(g[1], g[0], g[2], g[3], g[4])
	_, scoreA := d.branchScore(a)
	_, scoreB := d.branchScore(b)
	_, scoreC := d.branchScore(c)
	t.Logf("scores: %s %s %s", util.Th(scoreA), util.Th(scoreB), util.Th(scoreC))
	require.EqualValues(t, scoreA, scoreB)
	require.EqualValues(t, scoreA, scoreC)
}

// TestSharedScoreIncompleteBranch: an honest branch cut before the slot's consolidation, taking in
// only two chains' first moves, two fifths of the active capital, scores lower than a branch that
// consolidated the slot: its content is not shared.
func TestSharedScoreIncompleteBranch(t *testing.T) {
	defer reinitTestLedgerNoCoverageMonotonicity()()
	defer withSharedScore(true)()
	d := startShared(t)
	defer d.stopAndWait()
	early := d.milestone(d.first[0], d.first[1])
	g := d.consolidate(1, 2, 3, 4)
	complete := d.milestone(g[1], g[2], g[3], g[4])
	_, scoreE := d.branchScore(early)
	_, scoreC := d.branchScore(complete)
	t.Logf("early: score %s; complete: score %s", util.Th(scoreE), util.Th(scoreC))
	require.Greater(t, scoreC, scoreE)
}

// TestSharedScoreFewHonestChains is why the active capital is read from the parent's state. Chains 3
// and 4 attack; their branch takes in only chain 0 of the honest ones, so inside the branch the
// attackers hold two thirds of the capital. Against the active capital they hold two fifths, and
// their own moves stay unshared; the branch that consolidated the honest chains scores higher.
func TestSharedScoreFewHonestChains(t *testing.T) {
	defer reinitTestLedgerNoCoverageMonotonicity()()
	defer withSharedScore(true)()
	d := startShared(t)
	defer d.stopAndWait()
	a3 := d.milestone(d.first[3], d.first[0], d.first[4])
	d.storeTransactions(a3)
	attack := d.milestone(d.first[4], a3)
	g := d.consolidate(0, 1, 2)
	honest := d.milestone(g[0], g[1], g[2])
	covA, scoreA := d.branchScore(attack)
	covC, scoreC := d.branchScore(honest)
	t.Logf("attacker: coverage %s score %s; honest: coverage %s score %s", util.Th(covA), util.Th(scoreA), util.Th(covC), util.Th(scoreC))
	require.Greater(t, scoreC, scoreA)
}

// TestSharedScoreQuietCapital: three of the five chains, active in P's state, make no move in the
// slot. No content reaches half of the active capital, every branch's shared part is empty, and a
// complete branch and an early one (chain 1 taking in its own first move only) tie on score: the
// tie-break decides. The complete branch's cone consumes P's sequencer output, by an unshared move,
// and the early one does not: the tie-break term takes P's bonus back only where the output's weight
// is counted, so consuming it changes nothing.
func TestSharedScoreQuietCapital(t *testing.T) {
	defer reinitTestLedgerNoCoverageMonotonicity()()
	defer withSharedScore(true)()
	d := startShared(t)
	defer d.stopAndWait()
	g := d.consolidate(0, 1)
	complete := d.milestone(g[0], g[1])
	early := d.milestone(d.first[1], d.parent)
	covC, scoreC := d.branchScore(complete)
	covE, scoreE := d.branchScore(early)
	t.Logf("complete: coverage %s score %s; early: coverage %s score %s", util.Th(covC), util.Th(scoreC), util.Th(covE), util.Th(scoreE))
	require.Greater(t, covC, covE)
	require.EqualValues(t, scoreC, scoreE)
}

// TestSharedScoreOwnFinalAddsNothing: a branch's own final counts toward no support, since no sibling
// can contain another issuer's final. Chain 3 takes in chain 4's first move, so that move is held by
// two fifths of D. Chain 0 forks its final: a takes in chain 3's milestone holding the move, b does
// not, and a branch is cut from each. Were a's final counted with chain 0's weight, the move would be
// held by three fifths in a's branch only and a would score higher by chain 4's capital: the issuer's
// own capital lifting content in its own branch. With the final left out the move stays unshared and
// the two branches score the same, while a's classical coverage is higher.
func TestSharedScoreOwnFinalAddsNothing(t *testing.T) {
	defer reinitTestLedgerNoCoverageMonotonicity()()
	defer withSharedScore(true)()
	d := startShared(t)
	defer d.stopAndWait()
	g := d.consolidate(0, 1, 2, 3)
	g3 := d.milestone(g[3], d.first[4])
	d.storeTransactions(g3)
	a := d.milestone(g[0], g[1], g[2], g3)
	b := d.milestone(g[0], g[1], g[2], g[3])
	covA, scoreA := d.branchScore(a)
	covB, scoreB := d.branchScore(b)
	t.Logf("a: coverage %s score %s; b: coverage %s score %s", util.Th(covA), util.Th(scoreA), util.Th(covB), util.Th(scoreB))
	require.Greater(t, covA, covB)
	require.EqualValues(t, scoreB, scoreA)
}

// prefinalCase is the withheld pre-final of the shared coverage review. Chain 4 is an honest chain
// that comes late: only chain 3 takes it in (g3), so it is held by two fifths of D. With stampedLate
// its first move of the slot is stamped after SharedContentLastTick (it extends its output in P's
// state); otherwise it is the early first move that propagated late. The attacker is chain 0, alone or
// with sister chain 2: with sister false, chain 0 stamps a pre-final taking in g3 and withholds it with
// its final; with sister true, chain 2 does the same and chain 0's final takes chain 2's hidden
// milestone in. Either way the hidden milestone carries an attacker chain's weight to the late move in
// the attacker's branch only. The honest sibling, chain 1's final, takes in everything public: the
// consolidation and g3. It returns both branches' scores.
func prefinalCase(t *testing.T, sister, stampedLate bool) (scoreA, scoreH uint64) {
	d := startShared(t)
	defer d.stopAndWait()
	g := d.consolidate(0, 1, 2, 3)
	late := d.first[4]
	if stampedLate {
		late = d.milestoneAt(base.T(d.parent.Slot(), vertex.SharedContentLastTick+1), d.before[4].SequencerOutput().MustAsChainOutput(), nil, d.parent.ID())
		d.storeTransactions(late)
	}
	g3 := d.milestone(g[3], late)
	d.storeTransactions(g3)
	var attack *transaction.Transaction
	if sister {
		hidden := d.milestone(g[2], g3)
		d.storeTransactions(hidden)
		attack = d.milestone(g[0], g[1], hidden)
	} else {
		prefinal := d.milestone(g[0], g3)
		d.storeTransactions(prefinal)
		attack = d.milestone(prefinal, g[1], g[2])
	}
	require.LessOrEqual(t, attack.Timestamp().Tick, uint8(119))
	honest := d.milestone(g[1], g[0], g[2], g3)
	covA, scoreA := d.branchScore(attack)
	covH, scoreH := d.branchScore(honest)
	t.Logf("attacker: coverage %s score %s; honest: coverage %s score %s", util.Th(covA), util.Th(scoreA), util.Th(covH), util.Th(scoreH))
	require.EqualValues(t, covH, covA, "both branches hold the same content")
	return
}

// withContentLastTick sets SharedContentLastTick for the duration of a test.
func withContentLastTick(tick uint8) func() {
	saved := vertex.SharedContentLastTick
	vertex.SharedContentLastTick = tick
	return func() { vertex.SharedContentLastTick = saved }
}

// TestSharedScoreWithheldPrefinal: a milestone stamped in time and withheld carries its chain's
// weight in the attacker's branch only. Content stamped after SharedContentLastTick is never shared,
// so a chain arriving that late lifts no branch: the two branches score the same, and without the
// cutoff the attacker's scores higher by the late chain's capital. What the cutoff leaves is content
// stamped before it that honest chains still hold below half at the end of the slot: there the
// attacker still gains (kb/shared_coverage.md, what it guarantees).
func TestSharedScoreWithheldPrefinal(t *testing.T) {
	for _, sister := range []bool{false, true} {
		name := "own pre-final"
		if sister {
			name = "sister chain"
		}
		t.Run(name+", late chain after the cutoff", func(t *testing.T) {
			defer reinitTestLedgerNoCoverageMonotonicity()()
			defer withSharedScore(true)()
			scoreA, scoreH := prefinalCase(t, sister, true)
			require.EqualValues(t, scoreH, scoreA)
		})
		t.Run(name+", no cutoff", func(t *testing.T) {
			defer reinitTestLedgerNoCoverageMonotonicity()()
			defer withSharedScore(true)()
			defer withContentLastTick(math.MaxUint8)()
			scoreA, scoreH := prefinalCase(t, sister, true)
			require.Greater(t, scoreA, scoreH)
		})
		t.Run(name+", propagated late before the cutoff", func(t *testing.T) {
			defer reinitTestLedgerNoCoverageMonotonicity()()
			defer withSharedScore(true)()
			scoreA, scoreH := prefinalCase(t, sister, false)
			require.Greater(t, scoreA, scoreH)
		})
	}
}

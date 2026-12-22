package tests

import (
	"crypto/ed25519"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/core/workflow"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/utxodb"
	"github.com/lunfardo314/proxima/peering"
	"github.com/lunfardo314/proxima/sequencer"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/txstore"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

// lateDependencySetup is a node T that hears a running network A by gossip, and the transactions of a
// chain C, idle in A, on a branch B which lost its slot S: T attached nothing on B, so B's state is
// not committed on T.
//
//	P, a milestone of C in slot S-1 on the predecessor of B, not included in B. It produces an output
//	U, a transfer spending that output
//	M, a milestone of C in slot S endorsing B, which consumes P's chain output and the output of U
type lateDependencySetup struct {
	env     *workflowDummyEnvironment
	wrk     *workflow.Workflow
	b       base.TransactionID
	p, u, m *transaction.Transaction
	// uReleased lets the peer answer the pull of U
	uReleased atomic.Bool
}

func newLateDependencySetup(t *testing.T) *lateDependencySetup {
	const nSequencers = 4
	reinitTestLedger()

	// ---------- node A: the network ----------
	storeA := txstore.NewSimpleTxBytesStore(common.NewInMemoryKVStore())
	linkA := &gossipLink{from: "nodeA"}
	td := initWorkflowTestOnNetwork(t, nSequencers+1, storeA, linkA.peers(), true)
	require.NoError(t, td.wrk.EnsureLatestBranches())
	td.makeChainOrigins(nSequencers + 1)
	chainOriginsTxID, err := td.txBytesInForTestsChainOrigins()
	require.NoError(t, err)
	td.bootstrapSeq, err = newTestSequencer(td.wrk, td.bootstrapChainID, genesisPrivateKey,
		sequencer.WithName("boot"), sequencer.WithPace(5))
	require.NoError(t, err)
	td.bootstrapSeq.Start()
	t.Cleanup(func() { td.stopAndWait() })
	_, err = td.wrk.WaitUntilTransactionInHeaviestState(chainOriginsTxID, 30*time.Second)
	require.NoError(t, err)

	// the last chain stays idle, the rest run sequencers
	chainC := td.chainOrigins[nSequencers]
	td.chainOrigins = td.chainOrigins[:nSequencers]
	td.startSequencersWithTimeout(1000)

	// ---------- node T ----------
	ret := &lateDependencySetup{}
	ret.env = newWorkflowDummyEnvironment(copyStateStore(td.env.stateStore.(*common.InMemoryKVStore)),
		txstore.NewSimpleTxBytesStore(common.NewInMemoryKVStore()))
	ret.env.lrbFromStore.Store(true)
	ret.wrk = workflow.Start(ret.env, peering.NewPeersDummy(), workflow.OptionMaxConcurrentAttachers(200))
	t.Cleanup(ret.env.Stop)
	// the pull patience of a node, 6 slots, stretched: the cleanup period of the branches is not
	// scaled down with the slot of the test
	ret.env.pullRepeat, ret.env.pullAttempts = 100*time.Millisecond, 150
	answer := answerPullFrom(storeA, ret.wrk)
	var uID atomic.Pointer[base.TransactionID]
	ret.env.answerPull = func(txid base.TransactionID) {
		if id := uID.Load(); id == nil || *id != txid {
			answer(txid)
		} else if ret.uReleased.Load() {
			go ret.gossip(ret.u)
		}
	}
	linkA.add(ret.wrk)

	// B: a branch of a settled slot not committed on T, on a committed predecessor. BranchDataForSlot
	// and IsPending do not count as use of the branch
	var bData, predData *multistate.BranchData
	branches := ret.wrk.Branches()
	firstSlot := ledger.TimeNow().Slot + 3
	deadline := time.Now().Add(40 * ledger.SlotDuration())
	for bData == nil {
		require.True(t, time.Now().Before(deadline), "no uncommitted branch found")
		time.Sleep(ledger.SlotDuration() / 4)
		slot := ledger.TimeNow().Slot - 3
		if slot < firstSlot {
			continue
		}
		for _, bd := range branches.BranchDataForSlot(slot) {
			predID, ok := bd.PredecessorBranchID()
			if !ok || predID.Slot()+1 != slot || !branches.IsPending(bd.TxID()) || branches.IsPending(predID) {
				continue
			}
			if predData = branches.Get(predID); predData != nil {
				bData = bd
				break
			}
		}
	}
	ret.b = bData.TxID()
	slot := ret.b.Slot()
	predID := predData.TxID()
	t.Logf("B = %s, its predecessor %s, now slot %d", ret.b.StringShort(), predID.StringShort(), ledger.TimeNow().Slot)

	pub := td.privKeyAux.Public().(ed25519.PublicKey)
	// both milestones cover C's output in the state of their baseline, plus the baseline's branch inflation
	coverage := func(baseline *multistate.BranchData, ts base.LedgerTime) *uint64 {
		return util.Ref(ledger.Coverage(chainC.Output, chainC.ID, ts) + baseline.SequencerOutput.Output.Inflation())
	}
	milestone := func(par txbuilder_seq.MakeSimpleSequencerTransactionParams) *transaction.Transaction {
		par.SeqName, par.SignatureType, par.PrivateKey, par.PublicKey = "seqC", base.SignatureTypeED25519, td.privKeyAux, pub
		txBytes, err := txbuilder_seq.MakeSimpleSequencerTransaction(par)
		require.NoError(t, err)
		tx, err := transaction.ParseWithPartialValidation(txBytes)
		require.NoError(t, err)
		return tx
	}

	const amount = 1_000_000_000
	tsP := base.T(slot-1, 90)
	ret.p = milestone(txbuilder_seq.MakeSimpleSequencerTransactionParams{
		Timestamp:       tsP,
		ChainInput:      chainC,
		Endorsements:    []base.TransactionID{predID},
		WithdrawOutputs: []*ledger.Output{ledger.NewOutput(func(o *ledger.OutputBuilder) { o.WithTokenBalance(amount).WithLock(td.addrAux) })},
		CoverageDelta:   coverage(predData, tsP),
	})
	var pOut *ledger.OutputWithID
	ret.p.ForEachProducedOutput(func(_ byte, o *ledger.Output, oid base.OutputID) bool {
		if o.TokenBalance() == amount {
			pOut = &ledger.OutputWithID{ID: oid, Output: o}
		}
		return true
	})
	require.NotNil(t, pOut)

	uBytes, err := utxodb.MakeSimpleTransferTransaction(utxodb.NewTransferData(td.privKeyAux, td.addrAux, base.T(slot, 30)).
		MustWithInputs(pOut).
		WithAmount(amount).
		WithTargetLock(ledger.ChainLockFromChainID(chainC.ChainID)))
	require.NoError(t, err)
	ret.u, err = transaction.ParseWithPartialValidation(uBytes)
	require.NoError(t, err)

	tsM := base.T(slot, 60)
	ret.m = milestone(txbuilder_seq.MakeSimpleSequencerTransactionParams{
		Timestamp:        tsM,
		ChainInput:       ret.p.SequencerOutput().MustAsChainOutput(),
		AdditionalInputs: []*ledger.OutputWithID{ret.u.MustProducedOutputWithIDAt(0)},
		Endorsements:     []base.TransactionID{ret.b},
		CoverageDelta:    coverage(bData, tsM),
	})

	uID.Store(util.Ref(ret.u.ID()))
	return ret
}

// gossip delivers a transaction as a peer does, through every gate of the input queue
func (s *lateDependencySetup) gossip(tx *transaction.Transaction) {
	s.wrk.TxBytesInFromPeerQueued(tx.Bytes(), nil, "peer", tx.ID())
}

func (s *lateDependencySetup) status(tx *transaction.Transaction) (ret vertex.Status, err error) {
	if vid := s.wrk.GetVertex(tx.ID()); vid != nil {
		return vid.GetTxStatus(), vid.GetError()
	}
	return vertex.Undefined, nil
}

// deliverMilestones gossips P and M, and waits until P is attached and M waits for U on baseline B
func (s *lateDependencySetup) deliverMilestones(t *testing.T) {
	s.gossip(s.p)
	require.Eventually(t, func() bool {
		st, err := s.status(s.p)
		require.NoError(t, err)
		return st == vertex.Good
	}, 5*time.Second, 5*time.Millisecond, "P is not attached")
	s.gossip(s.m)
	require.Eventually(t, func() bool { return s.wrk.GetVertex(s.u.ID()) != nil },
		5*time.Second, 5*time.Millisecond, "M does not wait for U")
	require.True(t, s.wrk.Branches().IsPending(s.b), "B must not be committed by a waiting milestone")
}

// TestDependencyOnTime checks that the milestone M of the setup is valid: with U at hand it is Good.
func TestDependencyOnTime(t *testing.T) {
	s := newLateDependencySetup(t)
	s.uReleased.Store(true)
	s.gossip(s.p)
	s.gossip(s.m)
	require.Eventually(t, func() bool {
		st, err := s.status(s.m)
		require.NoError(t, err)
		return st == vertex.Good
	}, 10*time.Second, 5*time.Millisecond, "M is not attached")
	require.False(t, s.env.IsShuttingDown())
}

// TestLateDependency delivers the same valid milestone M while its input U is not available. M waits
// for U on baseline B, whose state nobody has asked for yet, and U arrives after the branch cache has
// dropped B. The node must go on running and must not reject M: other nodes may hold the state of B.
func TestLateDependency(t *testing.T) {
	s := newLateDependencySetup(t)

	// the last slot at which gossip of a milestone of slot S is accepted is S+12
	for ledger.TimeNow().Slot < s.b.Slot()+10 {
		time.Sleep(ledger.TickDuration())
	}
	require.True(t, s.wrk.Branches().IsPending(s.b))
	s.deliverMilestones(t)
	t.Logf("M waits for U at slot %d (S+%d)", ledger.TimeNow().Slot, ledger.TimeNow().Slot-s.b.Slot())

	require.Eventually(t, func() bool { return !s.wrk.Branches().IsPending(s.b) },
		20*ledger.SlotDuration(), ledger.TickDuration(), "B is not dropped from the cache")
	t.Logf("B left the cache at slot S+%d", ledger.TimeNow().Slot-s.b.Slot())
	s.uReleased.Store(true)

	// M's attacher gets U within a pull period; give it a few slots
	for i := 0; i < 5*base.TicksPerSlot && !s.env.IsShuttingDown(); i++ {
		time.Sleep(ledger.TickDuration())
	}
	st, err := s.status(s.m)
	t.Logf("M: %s, err: %v, shutting down: %v, baseline_state_missing: %d", st.String(), err, s.env.IsShuttingDown(), s.env.Counter("baseline_state_missing"))
	require.False(t, s.env.IsShuttingDown(), "a late dependency must not stop the node")
	require.NotEqual(t, vertex.Bad, st, "a state missing on this node is no verdict on M")
	require.Positive(t, s.env.Counter("baseline_state_missing"), "the missing-baseline-state path must have been exercised")
}

package tests

import (
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/core/workflow"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/peering"
	"github.com/lunfardo314/proxima/sequencer"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/unitrie/common"
	"github.com/lunfardo314/unitrie/immutable"
	"github.com/stretchr/testify/require"
)

// retainedFloorSetup is a long-running node A and a node R holding A's committed state with its
// retained-history floor moved to A's latest branch F, as a restore from a snapshot of F leaves it.
// B_old, older than F, commits a chain origin nothing spends afterwards.
type retainedFloorSetup struct {
	nodeA *workflowTestData
	wrkR  *workflow.Workflow
	bOld  base.TransactionID
	f     base.TransactionID
	fSlot uint32
}

func newRetainedFloorSetup(t *testing.T) *retainedFloorSetup {
	reinitTestLedger()
	require.True(t, ledger.L(base.MaxSlot).EnforceCoverageDeltaMonotonicity)

	nodeA := initWorkflowTest(t, 1)
	require.NoError(t, nodeA.wrk.EnsureLatestBranches())
	nodeA.makeChainOrigins(1)
	chainOriginsTxID, err := nodeA.txBytesInForTestsChainOrigins()
	require.NoError(t, err)

	nodeA.bootstrapSeq, err = newTestSequencer(nodeA.wrk, nodeA.bootstrapChainID, genesisPrivateKey,
		sequencer.WithName("boot"), sequencer.WithPace(5))
	require.NoError(t, err)
	nodeA.bootstrapSeq.Start()

	bOldVid, err := nodeA.wrk.WaitUntilTransactionInHeaviestState(chainOriginsTxID, 30*time.Second)
	require.NoError(t, err)
	bOld := bOldVid.ID()
	require.True(t, bOld.IsBranchTransaction())

	// let the network go on for a few slots, then stop it, so that F is a few slots after B_old
	time.Sleep(time.Duration(6) * ledger.L(0).SlotDuration())
	nodeA.bootstrapSeq.Stop()
	time.Sleep(ledger.L(0).SlotDuration())

	storeA := nodeA.env.stateStore.(*common.InMemoryKVStore)
	latest := multistate.FetchLatestBranches(storeA)
	require.NotEmpty(t, latest)
	fSlot := latest[0].Stem.ID.Slot()
	require.Greater(t, fSlot, bOld.Slot()+1)
	f := latest[0].Stem.ID.TransactionID()
	t.Logf("B_old = %s, floor F of node R = %s", bOld.StringShort(), f.StringShort())

	// the earliest-slot marker: partition immutable.PartitionOther + 2 (ledger/multistate/roots.go)
	storeR := copyStateStore(storeA)
	storeR.Set([]byte{byte(immutable.PartitionOther) + 2}, binary.BigEndian.AppendUint32(nil, fSlot))
	envR := newWorkflowDummyEnvironment(storeR, nodeA.txStore)
	wrkR := workflow.Start(envR, peering.NewPeersDummy(), workflow.OptionDisableMemDAGGC, workflow.OptionMaxConcurrentAttachers(200))
	t.Cleanup(envR.Stop)
	require.NoError(t, wrkR.EnsureLatestBranches())
	require.EqualValues(t, fSlot, wrkR.Branches().EarliestSlot())

	return &retainedFloorSetup{nodeA: nodeA, wrkR: wrkR, bOld: bOld, f: f, fSlot: fSlot}
}

// milestone builds a milestone of the aux key's chain. A nil coverage lets the builder compute one.
func (s *retainedFloorSetup) milestone(t *testing.T, ts base.LedgerTime, chainIn *ledger.OutputWithChainID, baseline *base.TransactionID, coverage *uint64) []byte {
	txBytes, _, err := txbuilder_seq.MakeSimpleSequencerTransactionWithInputLoader(txbuilder_seq.MakeSimpleSequencerTransactionParams{
		SeqName:          "seqM",
		Timestamp:        ts,
		ChainInput:       chainIn,
		ExplicitBaseline: baseline,
		SignatureType:    base.SignatureTypeED25519,
		PrivateKey:       s.nodeA.privKeyAux,
		PublicKey:        s.nodeA.privKeyAux.Public().(ed25519.PublicKey),
		CoverageDelta:    coverage,
	})
	require.NoError(t, err)
	return txBytes
}

// attachAndWait attaches txBytes and waits for the attacher's end, with or without a verdict
func attachUntilDone(t *testing.T, w *workflow.Workflow, txBytes []byte) (*vertex.WrappedTx, error) {
	var wg sync.WaitGroup
	var attErr error
	wg.Add(1)
	vid, err := attacher.AttachTransactionFromBytes(txBytes, w, attacher.WithAttachmentCallback(func(_ *vertex.WrappedTx, err error) {
		attErr = err
		wg.Done()
	}))
	require.NoError(t, err)
	wg.Wait()
	return vid, attErr
}

// TestRetainedFloorBaselineSameVerdict checks that a milestone newer than a node's retained-history
// floor, whose baseline lies below that floor, never gets a verdict that depends on the floor.
//
// M, of a slot after F, names B_old as its explicit baseline and declares a coverage delta that does not
// match its past cone. Node A, whose history reaches B_old, checks M against B_old and rejects it. Node R
// lacks B_old's state and cannot check M. The floor may stand in for the baseline only of a transaction no
// newer than the floor (the snapshot boundary of kb/dag_semantics.md), so R ends M's attachment without a
// verdict instead of accepting it unchecked. M2, which extends M's chain in the same slot, inherits the
// outcome on both.
func TestRetainedFloorBaselineSameVerdict(t *testing.T) {
	s := newRetainedFloorSetup(t)

	ts := notBeforePostBranch(base.T(s.fSlot+1, 40))
	txBytesM := s.milestone(t, ts, s.nodeA.chainOrigins[0], &s.bOld, util.Ref(uint64(12345)))

	vidA, _ := attachUntilDone(t, s.nodeA.wrk, txBytesM)
	vidR, errR := attachUntilDone(t, s.wrkR, txBytesM)
	t.Logf("node A: M %s, err: %v", vidA.GetTxStatus().String(), vidA.GetError())
	t.Logf("node R: M %s, attacher err: %v", vidR.GetTxStatus().String(), errR)

	require.Equal(t, vertex.Bad, vidA.GetTxStatus(), "node A checks M against B_old and rejects the declared coverage delta")
	// R gives no verdict: neither Good (unchecked) nor Bad (R cannot tell), and never a floor as baseline
	require.Equal(t, vertex.Undefined, vidR.GetTxStatus())
	require.True(t, errors.Is(errR, attacher.ErrBaselineBelowFloor), "unexpected attacher error on R: %v", errR)
	require.False(t, vidR.BaselineSubstituted())

	// M2: the next milestone of the same chain in the same slot; its baseline direction is M
	mChainOut, err := vidR.GetTransaction().SequencerOutput().AsChainOutput()
	require.NoError(t, err)
	txBytesM2 := s.milestone(t, ts.AddTicks(int(ledger.L(0).TransactionPaceSequencer)), mChainOut, nil, nil)

	// on A, M2 inherits M's rejection
	vidA2, _ := attachUntilDone(t, s.nodeA.wrk, txBytesM2)
	require.Equal(t, vertex.Bad, vidA2.GetTxStatus())

	// on R, M2 waits on M, which keeps getting no verdict: within a bounded window it must not turn Good,
	// which it did when it inherited the floor from M
	vidR2, err := attacher.AttachTransactionFromBytes(txBytesM2, s.wrkR)
	require.NoError(t, err)
	deadline := time.Now().Add(3 * ledger.L(0).SlotDuration())
	for time.Now().Before(deadline) {
		require.NotEqual(t, vertex.Good, vidR2.GetTxStatus(), "M2 accepted on R on top of an unchecked M")
		time.Sleep(50 * time.Millisecond)
	}
	require.Equal(t, vertex.Undefined, vidR2.GetTxStatus())
}

var computedCoverageRe = regexp.MustCompile(`computed=([0-9_]+)`)

// TestSequencerSkipsFloorBaselinedPastCone checks the sequencer's side of the snapshot boundary.
//
// M is dated in R's floor slot (after F), names B_old as its explicit baseline and declares a wrong
// coverage delta. The boundary relaxation of kb/dag_semantics.md applies to it: A rejects it, R accepts
// it against the substituted floor, unable to check it. MX, of the next slot, names F as its baseline,
// consumes M's chain output and declares the coverage delta R computes: Good on R, Bad on A through M.
// R's sequencer must not build on MX: a proposal whose past-cone delta holds M, by endorsing MX or by
// consuming its output, is refused, while the same proposal without it is built.
func TestSequencerSkipsFloorBaselinedPastCone(t *testing.T) {
	s := newRetainedFloorSetup(t)

	txBytesM := s.milestone(t, notBeforePostBranch(base.T(s.fSlot, 40)), s.nodeA.chainOrigins[0], &s.bOld, util.Ref(uint64(12345)))
	vidA, _ := attachUntilDone(t, s.nodeA.wrk, txBytesM)
	vidR, _ := attachUntilDone(t, s.wrkR, txBytesM)
	require.Equal(t, vertex.Bad, vidA.GetTxStatus())
	require.Equal(t, vertex.Good, vidR.GetTxStatus(), "the boundary slot is relaxed on R")
	require.True(t, vidR.BaselineSubstituted())

	mChainOut, err := vidR.GetTransaction().SequencerOutput().AsChainOutput()
	require.NoError(t, err)
	tsX := notBeforePostBranch(base.T(s.fSlot+1, 40))

	// the coverage delta R computes for MX, read off the rejection of a probe with a wrong declaration
	probe, _ := attachUntilDone(t, s.wrkR, s.milestone(t, tsX, mChainOut, &s.f, util.Ref(uint64(1))))
	require.Equal(t, vertex.Bad, probe.GetTxStatus())
	m := computedCoverageRe.FindStringSubmatch(probe.GetError().Error())
	require.Len(t, m, 2, "no computed coverage in: %v", probe.GetError())
	coverage, err := strconv.ParseUint(strings.ReplaceAll(m[1], "_", ""), 10, 64)
	require.NoError(t, err)

	tsX = tsX.AddTicks(1)
	txBytesX := s.milestone(t, tsX, mChainOut, &s.f, &coverage)
	vidXA, _ := attachUntilDone(t, s.nodeA.wrk, txBytesX)
	vidXR, _ := attachUntilDone(t, s.wrkR, txBytesX)
	require.Equal(t, vertex.Bad, vidXA.GetTxStatus())
	require.Equal(t, vertex.Good, vidXR.GetTxStatus(), "R accepts MX on top of the relaxed M")

	// R's sequencer chain output committed in F, as its first move extends it
	seqOut, err := s.wrkR.Branches().GetChainOutputFromBranch(s.f, s.nodeA.bootstrapChainID)
	require.NoError(t, err)
	extend := attacher.AttachOutputWithID(*seqOut, s.wrkR)
	targetTs := tsX.AddTicks(int(ledger.L(0).TransactionPaceSequencer))

	// control: the same proposal without MX is built
	a, err := attacher.NewIncrementalAttacherWithExplicitBaseline("control", s.wrkR, targetTs, extend, s.f)
	require.NoError(t, err)
	a.Close()

	// endorsing MX is refused
	_, err = attacher.NewIncrementalAttacher("endorse", s.wrkR, targetTs, extend, vidXR)
	require.True(t, errors.Is(err, attacher.ErrSubstitutedBaselineInPastCone), "endorsing MX: %v", err)

	// consuming MX's output is refused
	xOut := vertex.WrappedOutput{VID: vidXR, Index: vidXR.GetTransaction().SequencerOutput().ID.Index()}
	_, err = attacher.NewIncrementalAttacherWithExplicitBaseline("consume", s.wrkR, base.T(targetTs.Slot+1, 40), xOut, s.f)
	require.True(t, errors.Is(err, attacher.ErrSubstitutedBaselineInPastCone), "consuming MX: %v", err)
}

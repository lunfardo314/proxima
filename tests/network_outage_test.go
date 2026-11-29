package tests

import (
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/core/workflow"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/peering"
	"github.com/lunfardo314/proxima/sequencer"
	"github.com/lunfardo314/proxima/txstore"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

// TestNodeRecoversAfterNetworkOutage reproduces a node that lost its network for a few minutes and
// did not catch up after the network came back, until it was restarted.
//
// The nodes run in one process. Node A is the network: the bootstrap sequencer and nSequencers more,
// with its own transaction store. Node T starts from a copy of A's committed state with an empty
// transaction store and memDAG GC on, hears A by gossip and has its pulls answered from A's store, as
// from a peer. For outageSlots the link is bad, as on a node whose peers drop away: half of A's gossip
// is lost and no pull is answered, so the milestones T does receive wait on dependencies that never
// come and their attachers reach the pull deadline. Then the link is good again, and T must follow
// A's latest reliable branch within maxRecoverySlots.
//
// When the pull deadline marked a milestone Bad, every milestone built on it was Bad at once, and new
// milestones, built on those, renewed the wave faster than the memDAG TTL could end it: T never caught
// up. With no verdict but a single restart per dependent, spent while the link was still bad, T caught
// up only once the waiting attachers reached their memDAG TTL. The pull deadline is scaled down with
// the slot, keeping it well under the memDAG TTL as on a node.
func TestNodeRecoversAfterNetworkOutage(t *testing.T) {
	const (
		nSequencers      = 3 // sequencers on A besides the bootstrap one
		seqPace          = 5
		warmupSlots      = 5 // T follows A before the outage
		outageSlots      = 8 // slots the link is bad, several pull deadlines long
		maxRecoverySlots = 5 // T must follow A again within this many slots of the end of the outage
		inSyncSlots      = 1 // T follows A when its latest reliable branch is at most this many slots behind
	)
	reinitTestLedger()

	storeA := txstore.NewSimpleTxBytesStore(common.NewInMemoryKVStore())
	var outage atomic.Bool
	// a deterministic half of the transactions, by the last byte of the ID
	lost := func(txid base.TransactionID) bool { return outage.Load() && txid[len(txid)-1]%2 == 0 }
	linkA := &gossipLink{from: "nodeA", drop: lost}

	// ---------- node A: the network ----------
	nodeA := initWorkflowTestOnNetwork(t, nSequencers, storeA, linkA.peers(), true)
	require.NoError(t, nodeA.wrk.EnsureLatestBranches())
	nodeA.makeChainOrigins(nSequencers)
	chainOriginsTxID, err := nodeA.txBytesInForTestsChainOrigins()
	require.NoError(t, err)

	nodeA.bootstrapSeq, err = newTestSequencer(nodeA.wrk, nodeA.bootstrapChainID, genesisPrivateKey,
		sequencer.WithName("boot"),
		sequencer.WithPace(seqPace),
	)
	require.NoError(t, err)
	nodeA.bootstrapSeq.Start()
	defer nodeA.bootstrapSeq.Stop()

	_, err = nodeA.wrk.WaitUntilTransactionInHeaviestState(chainOriginsTxID, 30*time.Second)
	require.NoError(t, err)
	for i := 0; i < nSequencers; i++ {
		seq, err := newTestSequencer(nodeA.wrk, nodeA.chainOrigins[i].ChainID, nodeA.privKeyAux,
			sequencer.WithName(fmt.Sprintf("seq%d", i)),
			sequencer.WithPace(seqPace),
		)
		require.NoError(t, err)
		seq.Start()
		defer seq.Stop()
	}

	// ---------- node T: its own transaction store, hearing A ----------
	envT := newWorkflowDummyEnvironment(copyStateStore(nodeA.env.stateStore.(*common.InMemoryKVStore)),
		txstore.NewSimpleTxBytesStore(common.NewInMemoryKVStore()))
	envT.lrbFromStore.Store(true)
	envT.pullRepeat, envT.pullAttempts = 200*time.Millisecond, 5
	wrkT := workflow.Start(envT, peering.NewPeersDummy(), workflow.OptionMaxConcurrentAttachers(200))
	defer envT.Stop()
	answer := answerPullFrom(storeA, wrkT)
	envT.answerPull = func(txid base.TransactionID) {
		if !outage.Load() {
			answer(txid)
		}
	}
	linkA.add(wrkT)

	lrbSlot := func(w *workflow.Workflow) uint32 {
		if lrb := w.Branches().FindLatestReliableBranch(); lrb != nil {
			return lrb.Stem.ID.Slot()
		}
		return 0
	}
	logSlot := func(phase string) {
		t.Logf("%s slot %d: LRB A %d T %d, T att %d, vertices %d, reattach %d",
			phase, ledger.TimeNow().Slot, lrbSlot(nodeA.wrk), lrbSlot(wrkT), envT.Counter("att"), wrkT.NumVertices(), envT.Counter("reattach"))
	}
	waitSlots := func(n uint32, phase string) {
		until := ledger.TimeNow().Slot + n
		for ledger.TimeNow().Slot < until {
			time.Sleep(ledger.SlotDuration())
			logSlot(phase)
		}
	}

	waitSlots(warmupSlots, "warmup")
	outage.Store(true)
	waitSlots(outageSlots, "outage")
	outage.Store(false)

	healedSlot := ledger.TimeNow().Slot
	recovered := false
	for ledger.TimeNow().Slot < healedSlot+maxRecoverySlots {
		time.Sleep(ledger.SlotDuration())
		logSlot("healed")
		if slotA, slotT := lrbSlot(nodeA.wrk), lrbSlot(wrkT); slotT > healedSlot && slotT+inSyncSlots >= slotA {
			recovered = true
			break
		}
	}
	require.True(t, recovered, "T did not follow A within %d slots after the outage: LRB A %d, T %d",
		maxRecoverySlots, lrbSlot(nodeA.wrk), lrbSlot(wrkT))
}

package tests

import (
	"testing"
	"time"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/txstore"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

// TestPullDeadlineLeavesNoVerdict reproduces the wedge of a node whose network went away for a few
// minutes. Milestone A needs a producer transaction no peer delivers, so its attacher reaches the
// pull deadline. The network comes back: a peer now answers pulls with the producer, and milestone
// B, built on A's chain output, is attached. The deadline says only that the producer did not
// arrive in time, nothing about A, so B must restart A's attachment, A must pull the producer again,
// and both must solidify. When the deadline marked A Bad, B and every later milestone built on it
// inherited the verdict at once, a wave renewed by each new milestone that only a restart cleared.
func TestPullDeadlineLeavesNoVerdict(t *testing.T) {
	testData, txBytesProducer, txBytesA, txBytesB, txidA, cleanup := abandonedDependencySetup(t)
	defer cleanup()
	// the pull deadline comes in under a second, long before A's memDAG TTL; no peer answers yet
	testData.env.pullRepeat, testData.env.pullAttempts = 100*time.Millisecond, 3

	errA := attachAndWait(t, testData, txBytesA, 30*time.Second)
	require.ErrorIs(t, errA, attacher.ErrSolidificationDeadline)
	vidA := testData.wrk.GetVertex(txidA)
	require.NotNil(t, vidA)
	require.EqualValues(t, vertex.Undefined, vidA.GetTxStatus(), "a pull deadline is no verdict on A")

	// the network is back: a peer holds the producer and answers pulls; the node itself does not have it
	peerStore := txstore.NewSimpleTxBytesStore(common.NewInMemoryKVStore())
	_, err := peerStore.PersistTxBytes(txBytesProducer)
	require.NoError(t, err)
	testData.env.answerPull = answerPullFrom(peerStore, testData.wrk)

	errB := attachAndWait(t, testData, txBytesB, 30*time.Second)
	require.NoError(t, errB, "B must solidify by restarting A, which pulls the producer again")
	require.EqualValues(t, vertex.Good, vidA.GetTxStatus())
	require.False(t, testData.wrk.IsShuttingDown())
}

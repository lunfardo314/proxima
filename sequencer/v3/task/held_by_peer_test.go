package task

import (
	"testing"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// peerEnv is the part of the task environment heldByPeer reads: the own chain ID and the latest
// milestone of every sequencer. The embedded interface is nil; any other method would panic.
type peerEnv struct {
	environment
	ownID  base.ChainID
	latest map[*vertex.WrappedTx]base.ChainID
}

func (e *peerEnv) SequencerID() base.ChainID { return e.ownID }

func (e *peerEnv) LatestMilestonesDescending(filter ...func(seqID base.ChainID, vid *vertex.WrappedTx) bool) []*vertex.WrappedTx {
	ret := make([]*vertex.WrappedTx, 0)
	for vid, seqID := range e.latest {
		if len(filter) == 0 || filter[0](seqID, vid) {
			ret = append(ret, vid)
		}
	}
	return ret
}

// milestoneHolding makes a good sequencer vertex at ts whose past cone holds the given vertices.
func milestoneHolding(ts base.LedgerTime, held ...*vertex.WrappedTx) *vertex.WrappedTx {
	vid := vertex.WrapTxID(base.RandomTransactionID(true, 1, ts))
	pc := vertex.NewPastCone(nil, vid, ts, "test")
	for _, h := range held {
		pc.MarkVertexKnown(h)
	}
	vid.SetTxStatusGood(pc.PastConeBase, 0)
	return vid
}

// TestHeldByPeer covers the guard of the zone re-anchor: re-anchoring abandons the own latest
// milestone, which forks the own chain whenever a peer already holds that milestone. The guard
// must see a peer's latest milestone of the same slot holding it, and nothing else: the own
// chain's milestones and peers' milestones of other slots do not count.
func TestHeldByPeer(t *testing.T) {
	const slot = 1000
	ownID, peerID, otherID := base.RandomChainID(), base.RandomChainID(), base.RandomChainID()
	own := milestoneHolding(base.T(slot, 104))

	newTask := func(latest map[*vertex.WrappedTx]base.ChainID) *taskData {
		return &taskData{environment: &peerEnv{ownID: ownID, latest: latest}}
	}

	t.Run("no peers", func(t *testing.T) {
		require.False(t, newTask(map[*vertex.WrappedTx]base.ChainID{own: ownID}).heldByPeer(own))
	})
	t.Run("peer of the slot not holding it", func(t *testing.T) {
		peer := milestoneHolding(base.T(slot, 110))
		require.False(t, newTask(map[*vertex.WrappedTx]base.ChainID{own: ownID, peer: peerID}).heldByPeer(own))
	})
	t.Run("peer of the slot holding it", func(t *testing.T) {
		peer := milestoneHolding(base.T(slot, 110), own)
		other := milestoneHolding(base.T(slot, 111))
		require.True(t, newTask(map[*vertex.WrappedTx]base.ChainID{own: ownID, peer: peerID, other: otherID}).heldByPeer(own))
	})
	t.Run("own later milestone holding it does not count", func(t *testing.T) {
		later := milestoneHolding(base.T(slot, 110), own)
		require.False(t, newTask(map[*vertex.WrappedTx]base.ChainID{later: ownID}).heldByPeer(own))
	})
	t.Run("peer of another slot does not count", func(t *testing.T) {
		peer := milestoneHolding(base.T(slot+1, 9), own)
		require.False(t, newTask(map[*vertex.WrappedTx]base.ChainID{own: ownID, peer: peerID}).heldByPeer(own))
	})
}

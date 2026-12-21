package tippool

import (
	"testing"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// The last branch reported for a sequencer is its latest branch: a later milestone which is not a
// branch moves the latest milestone and leaves the branch.
func TestLastBranchKeptByMilestones(t *testing.T) {
	tips := &SequencerTips{latestSequencerData: make(map[base.ChainID]LatestSequencerTipData)}
	var seqID base.ChainID
	branch := base.RandomTransactionID(true, 1, base.T(10, 0))
	milestone := base.RandomTransactionID(true, 1, base.T(10, 12))
	require.True(t, branch.IsBranchTransaction())
	require.False(t, milestone.IsBranchTransaction())

	tips.updateLatestSequencerData(vertex.WrapTxID(milestone), seqID)
	require.Nil(t, tips.latestSequencerData[seqID].LastBranchTxID, "no branch seen yet")

	tips.updateLatestSequencerData(vertex.WrapTxID(branch), seqID)
	tips.updateLatestSequencerData(vertex.WrapTxID(milestone), seqID)
	data := tips.latestSequencerData[seqID]
	require.Equal(t, milestone, data.LatestMilestoneTxID)
	require.Equal(t, branch, *data.LastBranchTxID)
	require.Equal(t, 3, data.MilestoneCount)
}

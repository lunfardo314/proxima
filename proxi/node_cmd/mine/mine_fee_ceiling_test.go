package mine

import (
	"testing"

	"github.com/lunfardo314/proxima/consolidator"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/stretchr/testify/require"
)

// TestMinerFeeCeiling pins that the miner never pays a sequencer more than the fixed mine fee.
// A sequencer declares its own minimum fee, any amount: the inclusion fee is capped at the
// mine fee, and a target asking more is never drawn for a new delegation, even when it
// leaves delegators the most and so heads the delegation rating.
func TestMinerFeeCeiling(t *testing.T) {
	const prox = 1_000_000
	const a = 95 * prox
	m := &miner{
		consts: &txbuildercore.Constants{MineDelegationAmountProx: 50, SmallestAmountsPerBaseToken: prox, MineTagAlongFee: prox},
		cfg:    consolidator.Config{TargetDelegations: 1, TargetSize: 10_000 * prox},
		fee:    prox,
	}
	expensive := txbuildercore.SequencerCandidate{ID: base.ChainID{0xEE}, ShareLeft: 999, MinimumFee: 90 * prox}
	require.EqualValues(t, prox, m.inclusionFee(expensive), "capped at the fixed mine fee")
	cheap := txbuildercore.SequencerCandidate{ID: base.ChainID{1}, ShareLeft: 900, MinimumFee: prox / 10}
	require.EqualValues(t, prox/10, m.inclusionFee(cheap))

	active := map[base.ChainID]txbuildercore.SequencerCandidate{expensive.ID: expensive, cheap.ID: cheap}
	for i := 0; i < 100; i++ {
		p, ok := m.placeReward(a, 0, active, nil)
		require.True(t, ok)
		require.EqualValues(t, txbuildercore.MinePayoutDelegation, p.option)
		require.Equal(t, cheap.ID, p.target)
	}

	// with only the expensive target active there is nothing to pay into this round
	_, ok := m.placeReward(a, 0, map[base.ChainID]txbuildercore.SequencerCandidate{expensive.ID: expensive}, nil)
	require.False(t, ok)
}

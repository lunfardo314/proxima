package consolidator

import (
	"bytes"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/api/client"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/stretchr/testify/require"
)

// The tests below pin the ceiling on the tag-along fee (tag_along.max_fee). A sequencer
// declares its own minimum fee, any amount; the wallet pays at most the ceiling and leaves a
// target asking more out of every draw.

const testMaxFee = 1 * prox

// feeNode answers get_sequencer_target_info with the given minimum fee for every sequencer.
func feeNode(t *testing.T, minimumFee uint64) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, api.PathGetSequencerTargetInfo, r.URL.Path)
		_, _ = fmt.Fprintf(w, `{"minimum_fee":%d}`, minimumFee)
	}))
}

// A target asking more than the ceiling is never drawn as the tag-along target, though the
// rating alone only ranks it last and the draw leaves nobody out.
func TestTagAlongDrawLeavesOutFeeAboveCeiling(t *testing.T) {
	var cands []txbuildercore.SequencerCandidate
	for i := 0; i < 9; i++ {
		c := target(byte(i+1), 900, uint64(20_000+i)*prox)
		c.MinimumFee = prox / 10
		cands = append(cands, c)
	}
	expensive := target(0xEE, 900, 30_000*prox)
	expensive.MinimumFee = 1_000_000 * prox
	cands = append(cands, expensive)

	// without the filter the expensive target keeps a draw weight
	for _, r := range txbuildercore.RateSequencers(cands, txbuildercore.TagAlongCriteria) {
		if r.ID == expensive.ID {
			require.Positive(t, r.Weight)
		}
	}
	// with it, every possible draw lands on a target within the ceiling
	rated := txbuildercore.RateSequencers(txbuildercore.FeeAtMost(cands, testMaxFee), txbuildercore.TagAlongCriteria)
	require.Len(t, rated, 9)
	for r := 0; r < txbuildercore.DrawWeightTotal(len(rated)); r++ {
		require.NotEqual(t, expensive.ID, txbuildercore.DrawSequencer(rated, func(int) int { return r }).ID)
	}
}

// requiredTagAlongFee refuses a fee above the ceiling instead of paying it, and returns the
// larger of the sequencer's minimum and the wallet's preferred fee within it.
func TestRequiredTagAlongFeeCeiling(t *testing.T) {
	seq := target(0xEE, 900, 0).ID

	above := feeNode(t, 481*prox)
	defer above.Close()
	k := &Consolidator{cfg: Config{TagAlongFee: 1, TagAlongMaxFee: testMaxFee}, c: client.NewWithGoogleDNS(above.URL), log: &bytes.Buffer{}}
	_, err := k.requiredTagAlongFee(seq)
	require.ErrorContains(t, err, "tag_along.max_fee")

	within := feeNode(t, prox/10)
	defer within.Close()
	k.c = client.NewWithGoogleDNS(within.URL)
	fee, err := k.requiredTagAlongFee(seq)
	require.NoError(t, err)
	require.EqualValues(t, prox/10, fee)

	// the wallet's preferred fee above the ceiling is refused too, and is a configuration error
	k.cfg.TagAlongFee = 2 * testMaxFee
	_, err = k.requiredTagAlongFee(seq)
	require.Error(t, err)
	cfg := Config{Threshold: prox, Minimum: prox, MaxInputs: 2, CompactAt: 2, TargetDelegations: 1, TargetSize: prox,
		TagAlongFee: testMaxFee, TagAlongMaxFee: testMaxFee}
	require.NoError(t, cfg.Validate())
	cfg.TagAlongFee++
	require.ErrorContains(t, cfg.Validate(), "tag_along.max_fee")
}

// A random delegation target asking more than the ceiling is never drawn: a stop request to
// it would pay its fee. Here it leaves delegators the most, which would put it first in the
// delegation rating.
func TestDelegationDrawLeavesOutFeeAboveCeiling(t *testing.T) {
	ledger.ResetForTesting()
	ledger.InitWithTestingLedgerData()
	market := make(map[base.ChainID]txbuildercore.SequencerCandidate)
	for i := 0; i < 9; i++ {
		c := target(byte(i+1), 900, 30_000*prox)
		c.MinimumFee = prox / 10
		market[c.ID] = c
	}
	expensive := target(0xEE, 999, 30_000*prox)
	expensive.MinimumFee = 90 * prox
	market[expensive.ID] = expensive

	k := &Consolidator{cfg: Config{TagAlongMaxFee: testMaxFee}, consts: ledger.L(base.MaxSlot).Constants}
	for i := 0; i < 200; i++ {
		c, err := k.chooseDelegationTarget(market, 50*prox, nil)
		require.NoError(t, err)
		require.NotEqual(t, expensive.ID, c.ID)
	}
}

// A stop request whose target asks a fee above the ceiling is skipped, logged, and not
// retried within the tag-along window; the wallet's outputs stay untouched.
func TestAskStopSkipsFeeAboveCeiling(t *testing.T) {
	ledger.ResetForTesting()
	ledger.InitWithTestingLedgerData()
	consts := ledger.L(base.MaxSlot).Constants

	// the target fell under the minimum sequencer balance and asks the whole wallet as its fee
	under := target(0xEE, 999, 5_000*prox)
	under.MinBalance = 20_000 * prox
	under.MinimumFee = 3_000 * prox
	market := map[base.ChainID]txbuildercore.SequencerCandidate{under.ID: under}
	node := feeNode(t, under.MinimumFee)
	defer node.Close()

	var dID base.ChainID
	dID[0] = 1
	d := &ownDelegation{view: &txbuildercore.DelegationOutputView{ChainID: dID, Target: under.ID,
		State: txbuildercore.DelegateLockStateFrozen, LastFrozenEpoch: 1_000_000}}
	wallet := []*ledger.OutputWithID{out(2_000*prox, 1), out(1_000*prox, 2)}

	var log bytes.Buffer
	k := &Consolidator{cfg: Config{TagAlongFee: 1, TagAlongMaxFee: testMaxFee}, consts: consts, c: client.NewWithGoogleDNS(node.URL), log: &log}
	require.Same(t, d, askStopCandidate([]*ownDelegation{d}, market, map[base.ChainID]uint32{}, k.nowSlot(), consts), "the delegation is a stop candidate")
	require.Nil(t, k.askStopUnderMinimum([]*ownDelegation{d}, wallet, market), "nothing is consumed")
	require.Contains(t, log.String(), "skipped")
	require.Contains(t, k.askedStop, dID, "not asked again within the tag-along window")
}

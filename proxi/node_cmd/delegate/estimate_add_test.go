package delegate

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/api/client"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/stretchr/testify/require"
)

// TestEstimateWithAdd pins why `delegate chain <id> --add N` must estimate on
// the chain's balance plus N, the amount the transaction actually delegates.
// The node's /eval answers with an inflation of 1% of the amount, so the
// advance grows with it: a greedy target able to prepay the advance on the
// balance alone cannot prepay it on balance + N. Estimating on the balance
// reported such a target as affordable, and the delegation might never freeze.
func TestEstimateWithAdd(t *testing.T) {
	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, api.PathEval, r.URL.Path)
		var req api.EvalRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		resp := api.EvalResponse{}
		for _, src := range req.Sources {
			var amount uint64
			var slot, forSlots uint32
			_, err := fmt.Sscanf(src, "chainInflationMultiStep(u64/%d, u64/%d, u64/%d)", &amount, &slot, &forSlots)
			require.NoError(t, err)
			var v [8]byte
			binary.BigEndian.PutUint64(v[:], amount/100)
			resp.Results = append(resp.Results, api.EvalResult{Value: hex.EncodeToString(v[:])})
		}
		require.NoError(t, json.NewEncoder(w).Encode(&resp))
	}))
	defer node.Close()
	clnt := client.NewWithGoogleDNS(node.URL)

	const (
		balance = uint64(1_000_000)
		add     = uint64(500_000)
		cut     = uint16(500)
	)
	// greedy: advance = inflation x cut / 1000, so 5,000 on the balance and 7,500
	// on balance + N, against 6,000 the target has free above its storage deposit
	ti := &api.SequencerTargetInfo{Greedy: true, EpochDurationSlots: 600}
	ti.TokenBalance = 7_000
	ti.StorageDeposit = 1_000
	consts := &txbuildercore.Constants{}
	var target base.ChainID

	onBalance := estimateDelegation(consts, clnt, ti, balance, 1, cut, target, 1000)
	require.True(t, onBalance.affordable)
	require.EqualValues(t, 5_000, onBalance.advance)

	withAdd := estimateDelegation(consts, clnt, ti, balance+add, 1, cut, target, 1000)
	require.False(t, withAdd.affordable)
	require.EqualValues(t, 7_500, withAdd.advance)
	// the suggested cut is the largest the target can prepay on what is delegated
	require.True(t, withAdd.hasSuggestion)
	require.EqualValues(t, 400, withAdd.suggestedCut)
}

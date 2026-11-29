package consolidator

import (
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/api/client"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/stretchr/testify/require"
)

// TestMinDelegationAmount pins the minimum of a new delegation to the larger of
// the inflatable floor and the storage deposit of the delegation output itself.
// The delegation output is bigger than a sigLock one, so its deposit (41.75 PROX
// under the current schedule) is above the inflatable floor (about 30.7 PROX):
// an amount between the two must be refused before it is submitted, and the
// node would reject it with "storage deposit not met". The eval endpoint is
// served from the testing ledger, so the wallet path runs as against a node.
func TestMinDelegationAmount(t *testing.T) {
	ledger.ResetForTesting()
	ledger.InitWithTestingLedgerData()
	lib := ledger.L(base.MaxSlot)
	desc, err := easyfl.ReadLibraryFromJSON(easyfl.ToJSON(lib.Library, true, false))
	require.NoError(t, err)
	tlib, err := txbuildercore.NewLibrary(desc)
	require.NoError(t, err)

	node := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		require.Equal(t, api.PathEval, r.URL.Path)
		var req api.EvalRequest
		require.NoError(t, json.NewDecoder(r.Body).Decode(&req))
		var resp api.EvalResponse
		for _, src := range req.Sources {
			b, err := lib.EvalFromSource(lib.Library.NewGlobalDataNoTrace(nil), src)
			require.NoError(t, err)
			resp.Results = append(resp.Results, api.EvalResult{Value: hex.EncodeToString(b)})
		}
		require.NoError(t, json.NewEncoder(w).Encode(resp))
	}))
	defer node.Close()
	c := client.NewWithGoogleDNS(node.URL)
	consts := lib.Constants

	const slot = 357_000
	par := txbuildercore.DelegationInitOutputParams{
		Target: base.RandomChainID(), RequiredInflationCut: 600, StartSlot: slot,
	}
	floor, err := MinInflatableAmount(c, consts, slot)
	require.NoError(t, err)

	// an amount above the inflatable floor but under the deposit is refused
	par.Amount = floor + 1
	minAmt, err := MinDelegationAmount(c, tlib, consts, par)
	require.NoError(t, err)
	out, err := tlib.NewDelegationInitOutput(par)
	require.NoError(t, err)
	lout, err := ledger.OutputFromBytes(out.Bytes())
	require.NoError(t, err)
	deposit := lib.MinimumStorageDeposit(lout)
	require.Greater(t, deposit, floor, "the delegation output's deposit is the binding floor")
	require.Equal(t, deposit, minAmt)
	require.Less(t, par.Amount, minAmt)

	// at the minimum it is accepted, and the output meets the ledger's deposit
	par.Amount = minAmt
	got, err := MinDelegationAmount(c, tlib, consts, par)
	require.NoError(t, err)
	require.Equal(t, minAmt, got)
	out, err = tlib.NewDelegationInitOutput(par)
	require.NoError(t, err)
	lout, err = ledger.OutputFromBytes(out.Bytes())
	require.NoError(t, err)
	require.NoError(t, lout.EnoughAmountForStorageDeposit())

	// a large amount encodes longer, so its deposit is higher, and still met
	par.Amount = 1 << 40
	got, err = MinDelegationAmount(c, tlib, consts, par)
	require.NoError(t, err)
	require.Greater(t, got, minAmt)
	require.LessOrEqual(t, got, par.Amount)
}

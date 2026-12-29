// Package oracledata serves the oracle data page (kb/oracle_page.md): the oracle keys of a branch,
// each unfolded into its declarations or into its distinct values with the coverage behind them. Its
// data are the get_oracle_keys and get_oracle_values endpoints.
package oracledata

import (
	_ "embed"
	"net/http"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/api/logo"
)

//go:embed oracledata.html
var oracleDataHTML []byte

// page carries the horizontal lockup in the header and the bare mark as the tab icon, on the
// monitor's light palette.
var page = logo.Page(oracleDataHTML, logo.LockupOnLight, logo.MarkOnLight)

// Register wires the page into the supplied addHandler.
func Register(addHandler func(string, func(http.ResponseWriter, *http.Request))) {
	addHandler(api.PathOracle, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
}

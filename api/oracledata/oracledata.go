// Package oracledata serves the oracle data page (kb/oracle_data.md): the oracle data of the latest
// reliable branch, or of the branch before it, key by key with every sequencer's declaration. Its
// data is the get_oracle_data endpoint.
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
	addHandler(api.PathOracleData, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
}

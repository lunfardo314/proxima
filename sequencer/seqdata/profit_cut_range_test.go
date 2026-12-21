package seqdata

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// The data on the chain is free JSON, so profit_cut may be above 1000. Readers subtract the cut
// from 1000: it must read as the whole, while the data itself is kept as published.
func TestProfitCutAboveTheWhole(t *testing.T) {
	for _, c := range []struct {
		json string
		want uint16
	}{
		{`{"profit_cut":100}`, 100},
		{`{"profit_cut":1000}`, 1000},
		{`{"profit_cut":1001}`, 1000},
		{`{"profit_cut":65535}`, 1000},
	} {
		sd, err := FromBytes([]byte(c.json))
		require.NoError(t, err)
		require.Equal(t, c.want, sd.InflationProfitMarginPromille(), c.json)
		require.JSONEq(t, c.json, string(sd.Bytes()))
	}
}

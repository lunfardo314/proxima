package seqdata

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

// SetOracleValue refuses what the canonical rule would drop.
func TestSetOracleValueRefuses(t *testing.T) {
	sd := New()
	require.Error(t, sd.SetOracleValue("", "y", nil))
	require.Error(t, sd.SetOracleValue("123456789", "y", nil))
	require.Error(t, sd.SetOracleValue("a b", "y", nil))
	require.Error(t, sd.SetOracleValue("vote1", "", nil))
	require.Error(t, sd.SetOracleValue("vote1", "0xzz", nil))
	require.Nil(t, sd.Oracle)
}

// Clone copies the oracle configuration, so changing the clone leaves the original as it was.
func TestOracleClone(t *testing.T) {
	sd := New()
	require.NoError(t, sd.SetOracleValue("vote1", "y", nil))
	c := sd.Clone()
	c.RemoveOracleValue("vote1")
	require.Len(t, sd.Oracle, 1)
}

// The switch of the version declaration has three states, which survive a round trip; the clone's is its own.
func TestDeclareVersion(t *testing.T) {
	on, off := true, false
	for _, v := range []*bool{nil, &on, &off} {
		sd := New()
		sd.DeclareVersion = v
		back, err := FromBytes(sd.Bytes())
		require.NoError(t, err)
		require.Equal(t, v, back.DeclareVersion)
		require.Empty(t, back.UnknownKeys())
	}
	sd := New()
	sd.DeclareVersion = &on
	*sd.Clone().DeclareVersion = false
	require.True(t, *sd.DeclareVersion)
}

// OracleEntryValue reads the three shapes an entry may have, as proxi node seq info shows them: a plain
// string declared until removed, an object with an until slot, and a shape this build does not know.
func TestOracleEntryValue(t *testing.T) {
	v, until, ok := OracleEntryValue(json.RawMessage(`"y"`))
	require.True(t, ok)
	require.Equal(t, "y", v)
	require.Nil(t, until)

	v, until, ok = OracleEntryValue(json.RawMessage(`{"value":"0x01","until_slot":560000}`))
	require.True(t, ok)
	require.Equal(t, "0x01", v)
	require.NotNil(t, until)
	require.EqualValues(t, 560000, *until)

	_, _, ok = OracleEntryValue(json.RawMessage(`{"source":"https://example.org/btcusd"}`))
	require.False(t, ok)
}

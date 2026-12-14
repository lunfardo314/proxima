package seqdata

import (
	"encoding/json"
	"testing"

	"github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/stretchr/testify/require"
)

// The oracle configuration: a plain string is declared at every slot, an until_slot entry up to that
// slot inclusive, hex values decode to raw bytes, and an entry of an unknown shape is kept but not
// declared.
func TestOracleDeclaration(t *testing.T) {
	sd := New()
	require.NoError(t, sd.SetOracleValue("vote1", "y", nil))
	until := uint32(100)
	require.NoError(t, sd.SetOracleValue("vote2", "0x01", &until))
	sd.Oracle["BTC/USD"] = []byte(`{"source":"https://example.org/btcusd","max_age":6}`)

	back, err := FromBytes(sd.Bytes())
	require.NoError(t, err)
	require.Len(t, back.Oracle, 3, "every entry survives a round trip, the unknown shape too")

	at100 := oracle.DeclaredSet(back.OracleDeclaration(100, nil))
	require.Equal(t, []oracle.Pair{{Key: []byte("vote1"), Value: []byte("y")}, {Key: []byte("vote2"), Value: []byte{1}}}, at100)
	at101 := oracle.DeclaredSet(back.OracleDeclaration(101, nil))
	require.Equal(t, []oracle.Pair{{Key: []byte("vote1"), Value: []byte("y")}}, at101)

	back.RemoveOracleValue("vote1")
	back.RemoveOracleValue("BTC/USD")
	require.Nil(t, back.OracleDeclaration(101, nil))
	require.NotNil(t, back.OracleDeclaration(100, nil))
}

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

// The node config's oracle section applies to the keys the sequencer data does not configure; a key
// set in both is declared with the sequencer data's value.
func TestOracleDeclarationNodeConfig(t *testing.T) {
	sd := New()
	require.NoError(t, sd.SetOracleValue("vote1", "y", nil))
	nodeCfg := map[string]json.RawMessage{
		"vote1": json.RawMessage(`"n"`),
		"vote2": json.RawMessage(`{"value":"0x02","until_slot":50}`),
	}
	require.Equal(t, []oracle.Pair{{Key: []byte("vote1"), Value: []byte("y")}, {Key: []byte("vote2"), Value: []byte{2}}},
		oracle.DeclaredSet(sd.OracleDeclaration(50, nodeCfg)))
	require.Equal(t, []oracle.Pair{{Key: []byte("vote1"), Value: []byte("y")}},
		oracle.DeclaredSet(sd.OracleDeclaration(51, nodeCfg)))
	require.Len(t, sd.Oracle, 1, "the node config is not written into the sequencer data")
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

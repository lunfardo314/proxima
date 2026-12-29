package oracle

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
	"github.com/stretchr/testify/require"
)

func raw(m map[string]string) map[string]json.RawMessage {
	ret := make(map[string]json.RawMessage, len(m))
	for k, v := range m {
		ret[k] = json.RawMessage(v)
	}
	return ret
}

func sorted(keys []string) []string {
	slices.Sort(keys)
	return keys
}

// Static values, as votes are: a plain string holds at every slot, an until_slot entry up to that slot
// inclusive, 0x is raw bytes, and what is not understood or out of bounds has no value.
func TestStaticValues(t *testing.T) {
	cfg := &Config{Node: &NodeConfig{}, SeqData: &seqdata.SequencerData{Oracle: raw(map[string]string{
		"vote1":     `"y"`,
		"vote2":     `{"value":"0x01","until_slot":100}`,
		"BTC/USD":   `{"source":"https://example.org/btcusd","max_age":6}`,
		"badhex":    `"0xzz"`,
		"empty":     `""`,
		"long":      `"` + strings.Repeat("x", 256) + `"`,
		"123456789": `"y"`,
	})}, Slot: 100}
	require.Equal(t, []byte("y"), GetOracleValue("vote1", cfg))
	require.Equal(t, []byte{1}, GetOracleValue("vote2", cfg))
	for _, k := range []string{"BTC/USD", "badhex", "empty", "long", "123456789", "absent"} {
		require.Nil(t, GetOracleValue(k, cfg), k)
	}
	cfg.Slot = 101
	require.Equal(t, []byte("y"), GetOracleValue("vote1", cfg))
	require.Nil(t, GetOracleValue("vote2", cfg))
}

// The sequencer data wins over the node config, also with an entry no longer in force; the node config
// supplies the keys the sequencer data does not have. Every key is listed once.
func TestSequencerDataWins(t *testing.T) {
	cfg := &Config{
		SeqData: &seqdata.SequencerData{Oracle: raw(map[string]string{"vote1": `"y"`, "vote2": `{"value":"y","until_slot":50}`})},
		Node:    &NodeConfig{Values: raw(map[string]string{"vote1": `"n"`, "vote2": `"n"`, "vote3": `"n"`})},
		Slot:    51,
	}
	require.Equal(t, []string{"ver", "vote1", "vote2", "vote3"}, sorted(cfg.Keys()))
	require.Equal(t, []byte("y"), GetOracleValue("vote1", cfg))
	require.Nil(t, GetOracleValue("vote2", cfg))
	require.Equal(t, []byte("n"), GetOracleValue("vote3", cfg))
}

// The version of the node is declared by default. Its switch in the sequencer data decides, then the one
// of the node config; a static value under its key is ignored in both.
func TestVersion(t *testing.T) {
	on, off := true, false
	for _, c := range []struct {
		seqData, node *bool
		declared      bool
	}{
		{nil, nil, true}, {nil, &on, true}, {nil, &off, false},
		{&on, nil, true}, {&on, &off, true},
		{&off, nil, false}, {&off, &on, false},
	} {
		cfg := &Config{
			SeqData: &seqdata.SequencerData{DeclareVersion: c.seqData, Oracle: raw(map[string]string{KeyVersion: `"v0"`})},
			Node:    &NodeConfig{DeclareVersion: c.node, Values: raw(map[string]string{KeyVersion: `"v0"`})},
		}
		require.Equal(t, []string{KeyVersion}, cfg.Keys())
		if c.declared {
			require.Equal(t, []byte(global.Version), GetOracleValue(KeyVersion, cfg))
		} else {
			require.Nil(t, GetOracleValue(KeyVersion, cfg))
		}
	}
}

// The list of built-in keys and their implementations match.
func TestBuiltinKeys(t *testing.T) {
	require.Len(t, builtin, len(Keys()))
	for _, k := range Keys() {
		require.True(t, IsBuiltin(k))
	}
}

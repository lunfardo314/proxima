// Package oracle provides the oracle values a sequencer declares (kb/oracle_data.md): which keys, and
// the value of each at a slot, from the sequencer's configuration. It is where new kinds of oracle
// values are added. When values are declared, and how they are collected and serialized, is not its
// concern: that is the transaction builder's, over package ledger/oracle.
package oracle

import (
	"encoding/json"

	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
)

// KeyVersion is the key of the node's version string.
const KeyVersion = "ver"

type (
	// NodeConfig is what the node's configuration file says about oracle values. It applies where the
	// sequencer data, which is on the ledger, says nothing: the sequencer data wins.
	NodeConfig struct {
		// Values are the static values by key, in the format of the sequencer data's.
		Values map[string]json.RawMessage
		// DeclareVersion switches the declaration of KeyVersion; nil when not set.
		DeclareVersion *bool
	}

	// Config is all that determines the values of a sequencer: both configurations, and the slot the
	// values are declared in.
	Config struct {
		Node    *NodeConfig
		SeqData *seqdata.SequencerData
		Slot    uint32
	}
)

// builtin are the values this build provides itself. A static value configured under a key of these
// is ignored.
var builtin = map[string]func(cfg *Config) []byte{
	KeyVersion: versionValue,
}

// Keys lists the built-in keys.
func Keys() []string {
	return []string{KeyVersion}
}

// IsBuiltin tells whether the key is one of Keys.
func IsBuiltin(key string) bool {
	_, ok := builtin[key]
	return ok
}

// Keys lists the keys which may have a value under the configuration, each once: the built-in ones and
// those configured with a static value, as votes are.
func (cfg *Config) Keys() []string {
	ret := Keys()
	for k := range cfg.SeqData.Oracle {
		if !IsBuiltin(k) {
			ret = append(ret, k)
		}
	}
	for k := range cfg.Node.Values {
		if _, ok := cfg.SeqData.Oracle[k]; !ok && !IsBuiltin(k) {
			ret = append(ret, k)
		}
	}
	return ret
}

// GetOracleValue returns the value of the key under the configuration, nil when it is not available: the
// key is not configured or is switched off, its last slot has passed, or its entry is not understood by
// this build or out of the bounds of oracle data.
func GetOracleValue(key string, cfg *Config) []byte {
	get := staticValue
	if f, ok := builtin[key]; ok {
		get = func(_ string, cfg *Config) []byte { return f(cfg) }
	}
	v := get(key, cfg)
	if !oracle.ValidKey([]byte(key)) || !oracle.ValidValue(v) {
		return nil
	}
	return v
}

// staticValue is the value configured for the key, as an operator sets a vote. An entry of the sequencer
// data decides alone, also when it is no longer in force.
func staticValue(key string, cfg *Config) []byte {
	raw, ok := cfg.SeqData.Oracle[key]
	if !ok {
		raw, ok = cfg.Node.Values[key]
	}
	if !ok {
		return nil
	}
	v, until, ok := seqdata.OracleEntryValue(raw)
	if !ok || (until != nil && cfg.Slot > *until) {
		return nil
	}
	ret, err := seqdata.OracleValueBytes(v)
	if err != nil {
		return nil
	}
	return ret
}

// versionValue is the version string of the node, declared unless switched off.
func versionValue(cfg *Config) []byte {
	on := cfg.SeqData.DeclareVersion
	if on == nil {
		on = cfg.Node.DeclareVersion
	}
	if on != nil && !*on {
		return nil
	}
	return []byte(global.Version)
}

package seqdata

import (
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"strings"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/lines"
)

// SequencerData holds sequencer configuration metadata stored in sequencer outputs.
// Serialized as compact JSON (omitempty).
//
// Freeze bounds are opt-in: absent freeze_bounds means the coverage contribution
// upper bound is not enforced when freezing delegations.
type SequencerData struct {
	SeqName             string `json:"name,omitempty"`
	MinFee              uint64 `json:"fee,omitempty"`
	ProfitPromille      uint16 `json:"profit_cut,omitempty"`
	Greedy              bool   `json:"greedy,omitempty"`
	PaceValue           byte   `json:"pace,omitempty"`
	EnforceFreezeBounds bool   `json:"freeze_bounds,omitempty"`
	// MinTopUp is the smallest top-up request this sequencer takes, in motes;
	// absent or below the ledger-wide floor means the floor.
	MinTopUp uint64 `json:"min_topup,omitempty"`
	// MaxFrozen is the most frozen coverage, in motes, the sequencer takes on:
	// it freezes a delegation only while its frozen coverage stays at or under
	// it. nil (key absent) means unlimited; 0 means it freezes nothing, so once
	// the freezes it holds run out it can be stopped at no loss. A pointer,
	// because absent and 0 mean opposite things. Spec: kb/seq_decommission.md.
	MaxFrozen *uint64 `json:"max_frozen,omitempty"`
	// MaxFrozenDelegations caps how many delegations the sequencer freezes into
	// any one epoch: a freeze goes into a reachable epoch holding fewer, or waits.
	// It keeps the re-freeze burst at each epoch boundary to a milestone or two.
	// nil (key absent) means DefaultMaxFrozenDelegations; 0 means it freezes nothing.
	MaxFrozenDelegations *uint32 `json:"max_frozen_delegations,omitempty"`
	// Bonus is the branch bonus this sequencer asks, in motes (library upgrade 7): committed on
	// every milestone and minted on its branches. nil (key absent) means DefaultBranchBonus.
	// A pointer, because absent and 0 mean different things; 0 is raised to the ledger's 1 mote.
	Bonus *uint64 `json:"bonus,omitempty"`
	// Decommissioning tells readers the sequencer plans to stop. A hint for wallets placing
	// delegations; the sequencer itself behaves as before. Spec: kb/seq_decommission.md.
	Decommissioning bool `json:"decommissioning,omitempty"`
	// AltTarget is the sequencer the controller suggests for delegations to this one while it is
	// decommissioning or down. nil when none.
	AltTarget *base.ChainID `json:"alt_target,omitempty"`
	// Oracle is the oracle configuration (kb/oracle_data.md): per oracle key, a static value as a
	// string, or {"value": ..., "until_slot": N} for a value declared up to slot N inclusive. A value
	// is UTF-8, or 0x followed by hex for raw bytes. Entries are kept as raw JSON and read only when
	// declaring, so an entry of a shape this build does not know survives and is not declared.
	Oracle map[string]json.RawMessage `json:"oracle,omitempty"`

	// extra carries keys this build does not recognise. They are parsed
	// verbatim and re-emitted on serialization, so updating a sequencer from a
	// build that predates a key does not silently erase it.
	extra map[string]json.RawMessage
}

// Defaults seeded into every new sequencer: a twentieth of the delegation
// inflation kept, and a minimum tag-along fee of a tenth of a base token. The bootstrap
// sequencer at genesis takes the cut but asks no fee (ledger.GenesisOutput).
const (
	DefaultProfitMarginPromille uint16 = 50
	DefaultMinimumFee           uint64 = 100_000
	// DefaultMaxFrozenDelegations is the per-epoch freeze cap when the sequencer
	// data does not set one
	DefaultMaxFrozenDelegations uint32 = 300
	// DefaultBranchBonus is the branch bonus asked when the sequencer data sets none: the
	// ledger's upper bound, from which competition between sequencers pushes it down
	DefaultBranchBonus uint64 = 5_000_000
	// MinBranchBonus is the least branch bonus the ledger accepts, 1 mote
	MinBranchBonus uint64 = 1
)

func New() *SequencerData {
	return &SequencerData{}
}

// NewWithDefaults is New with the default cut and minimum fee set.
func NewWithDefaults() *SequencerData {
	return New().SetSeqProfitMarginPromille(DefaultProfitMarginPromille).SetMinimumFee(DefaultMinimumFee)
}

func (sd *SequencerData) Clone(modify ...func(sdUpdated *SequencerData)) *SequencerData {
	cp := *sd
	ret := &cp
	if sd.MaxFrozen != nil {
		v := *sd.MaxFrozen
		ret.MaxFrozen = &v
	}
	if sd.MaxFrozenDelegations != nil {
		v := *sd.MaxFrozenDelegations
		ret.MaxFrozenDelegations = &v
	}
	if sd.Bonus != nil {
		v := *sd.Bonus
		ret.Bonus = &v
	}
	if sd.AltTarget != nil {
		v := *sd.AltTarget
		ret.AltTarget = &v
	}
	if len(sd.Oracle) > 0 {
		ret.Oracle = make(map[string]json.RawMessage, len(sd.Oracle))
		for k, v := range sd.Oracle {
			ret.Oracle[k] = v
		}
	}
	if len(sd.extra) > 0 {
		ret.extra = make(map[string]json.RawMessage, len(sd.extra))
		for k, v := range sd.extra {
			ret.extra[k] = v
		}
	}
	if len(modify) > 0 {
		modify[0](ret)
	}
	return ret
}

func (sd *SequencerData) Name() string {
	return sd.SeqName
}

func (sd *SequencerData) SetName(name string) *SequencerData {
	sd.SeqName = name
	return sd
}

func (sd *SequencerData) MinimumFee() uint64 {
	return sd.MinFee
}

func (sd *SequencerData) SetMinimumFee(fee uint64) *SequencerData {
	sd.MinFee = fee
	return sd
}

// BranchBonus returns the branch bonus this sequencer asks, in motes, within the interval the
// ledger accepts, [MinBranchBonus, DefaultBranchBonus].
func (sd *SequencerData) BranchBonus() uint64 {
	if sd.Bonus == nil {
		return DefaultBranchBonus
	}
	return min(max(*sd.Bonus, MinBranchBonus), DefaultBranchBonus)
}

// SetBranchBonus sets the branch bonus asked, in motes.
func (sd *SequencerData) SetBranchBonus(amount uint64) *SequencerData {
	sd.Bonus = &amount
	return sd
}

// RemoveBranchBonus returns the branch bonus to DefaultBranchBonus.
func (sd *SequencerData) RemoveBranchBonus() *SequencerData {
	sd.Bonus = nil
	return sd
}

func (sd *SequencerData) MinimumTopUp() uint64 {
	return sd.MinTopUp
}

func (sd *SequencerData) SetMinimumTopUp(amount uint64) *SequencerData {
	sd.MinTopUp = amount
	return sd
}

// MaxFrozenCoverage returns the bound on the sequencer's frozen coverage;
// limited is false when there is none.
func (sd *SequencerData) MaxFrozenCoverage() (bound uint64, limited bool) {
	if sd.MaxFrozen == nil {
		return 0, false
	}
	return *sd.MaxFrozen, true
}

// SetMaxFrozenCoverage sets the bound on the sequencer's frozen coverage.
func (sd *SequencerData) SetMaxFrozenCoverage(bound uint64) *SequencerData {
	sd.MaxFrozen = &bound
	return sd
}

// RemoveMaxFrozenCoverage leaves the sequencer's frozen coverage unlimited.
func (sd *SequencerData) RemoveMaxFrozenCoverage() *SequencerData {
	sd.MaxFrozen = nil
	return sd
}

// MaxFrozenDelegationsPerEpoch is the per-epoch freeze cap, the default applied.
func (sd *SequencerData) MaxFrozenDelegationsPerEpoch() uint32 {
	if sd.MaxFrozenDelegations == nil {
		return DefaultMaxFrozenDelegations
	}
	return *sd.MaxFrozenDelegations
}

// SetMaxFrozenDelegationsPerEpoch sets the per-epoch freeze cap.
func (sd *SequencerData) SetMaxFrozenDelegationsPerEpoch(n uint32) *SequencerData {
	sd.MaxFrozenDelegations = &n
	return sd
}

// RemoveMaxFrozenDelegationsPerEpoch returns the per-epoch freeze cap to the default.
func (sd *SequencerData) RemoveMaxFrozenDelegationsPerEpoch() *SequencerData {
	sd.MaxFrozenDelegations = nil
	return sd
}

// FreezesNothing is true when either cap is 0: the bound on frozen coverage
// or the per-epoch count.
func (sd *SequencerData) FreezesNothing() bool {
	return (sd.MaxFrozen != nil && *sd.MaxFrozen == 0) || sd.MaxFrozenDelegationsPerEpoch() == 0
}

// IsDecommissioning reports the decommissioning hint.
func (sd *SequencerData) IsDecommissioning() bool {
	return sd.Decommissioning
}

func (sd *SequencerData) SetDecommissioning(on bool) *SequencerData {
	sd.Decommissioning = on
	return sd
}

// AlternativeTarget returns the suggested alternative delegation target, nil when none.
func (sd *SequencerData) AlternativeTarget() *base.ChainID {
	return sd.AltTarget
}

// SetAlternativeTarget sets the suggested alternative delegation target; nil removes it.
func (sd *SequencerData) SetAlternativeTarget(id *base.ChainID) *SequencerData {
	if id == nil {
		sd.AltTarget = nil
		return sd
	}
	v := *id
	sd.AltTarget = &v
	return sd
}

// InflationProfitMarginPromille is the sequencer's cut, at most 1000: the data on the chain is
// free JSON, and callers subtract the cut from 1000.
func (sd *SequencerData) InflationProfitMarginPromille() uint16 {
	return min(sd.ProfitPromille, 1000)
}

func (sd *SequencerData) SetSeqProfitMarginPromille(margin uint16) *SequencerData {
	sd.ProfitPromille = margin
	return sd
}

func (sd *SequencerData) InflationProfitMargin(amount uint64) uint64 {
	p := sd.InflationProfitMarginPromille()
	if p == 0 {
		return 0
	}
	if p > 1000 {
		return amount
	}
	if amount > math.MaxUint64/uint64(p) {
		return 0
	}
	return (amount * uint64(p)) / 1000
}

func (sd *SequencerData) Pace() byte {
	return sd.PaceValue
}

func (sd *SequencerData) SetPace(pace byte) *SequencerData {
	sd.PaceValue = pace
	return sd
}

func (sd *SequencerData) SetGreedy(greedy bool) *SequencerData {
	sd.Greedy = greedy
	return sd
}

func (sd *SequencerData) IsGreedy() bool {
	return sd.Greedy
}

func (sd *SequencerData) SetEnforceFreezeBounds(enforce bool) *SequencerData {
	sd.EnforceFreezeBounds = enforce
	return sd
}

func (sd *SequencerData) IsFreezeBoundsEnforced() bool {
	return sd.EnforceFreezeBounds
}

// UnknownKeys returns the keys this build does not recognise, retained verbatim
// from the parsed JSON. Nil when the data carried none.
func (sd *SequencerData) UnknownKeys() map[string]json.RawMessage {
	return sd.extra
}

// alias sheds the custom JSON methods so the struct fields can be
// (un)marshalled by the reflect-based encoder without recursing.
type alias SequencerData

// MarshalJSON emits the known fields (omitempty) merged with any unrecognised
// keys. Always goes through a map so the key order is the map encoder's sorted
// order in every case — these bytes live in a UTXO, so the same logical value
// must always produce the same bytes.
func (sd SequencerData) MarshalJSON() ([]byte, error) {
	known, err := json.Marshal(alias(sd))
	if err != nil {
		return nil, err
	}
	m := make(map[string]json.RawMessage)
	if err = json.Unmarshal(known, &m); err != nil {
		return nil, err
	}
	for k, v := range sd.extra {
		// a known key always wins; extra only fills what this build lacks
		if _, taken := m[k]; !taken {
			m[k] = v
		}
	}
	return json.Marshal(m)
}

// UnmarshalJSON fills the known fields and retains everything else in extra.
func (sd *SequencerData) UnmarshalJSON(data []byte) error {
	var known alias
	if err := json.Unmarshal(data, &known); err != nil {
		return err
	}
	*sd = SequencerData(known)

	var m map[string]json.RawMessage
	if err := json.Unmarshal(data, &m); err != nil {
		return err
	}
	for _, k := range knownKeys {
		delete(m, k)
	}
	if len(m) > 0 {
		sd.extra = m
	}
	return nil
}

// knownKeys lists every tag this build owns. Listed explicitly rather than
// derived by re-marshalling, because omitempty hides zero-valued fields and an
// explicitly zero known key would then be misfiled as unrecognised.
var knownKeys = []string{"name", "fee", "profit_cut", "greedy", "pace", "freeze_bounds", "min_topup", "max_frozen", "max_frozen_delegations", "bonus", "decommissioning", "alt_target", "oracle"}

// Bytes returns compact JSON serialization (no extra whitespace).
func (sd *SequencerData) Bytes() []byte {
	data, err := json.Marshal(sd)
	util.AssertNoError(err, "SequencerData.Bytes:")
	return data
}

// FromBytes deserializes SequencerData from JSON bytes. Unrecognised keys are
// accepted and retained.
func FromBytes(data []byte) (ret SequencerData, err error) {
	if len(data) == 0 {
		return SequencerData{}, nil
	}
	err = json.Unmarshal(data, &ret)
	return
}

// Lines returns pretty-formatted JSON representation. Each JSON line is added
// separately so the caller's prefix indents the whole block, not just its
// first line.
func (sd *SequencerData) Lines(prefix ...string) *lines.Lines {
	ln := lines.New(prefix...)
	data, err := json.MarshalIndent(sd, "", "  ")
	if err != nil {
		ln.Add("(json marshal error: %v)", err)
		return ln
	}
	for _, l := range strings.Split(string(data), "\n") {
		ln.Add("%s", l)
	}
	return ln
}

// oracleEntry is the object form of an oracle configuration entry.
type oracleEntry struct {
	Value     *string `json:"value"`
	UntilSlot *uint32 `json:"until_slot,omitempty"`
}

// OracleEntryValue parses one oracle configuration entry: its value and, for the object form, the
// last slot it is declared in (nil when declared until removed). ok is false for a shape this build
// does not know.
func OracleEntryValue(raw json.RawMessage) (value string, untilSlot *uint32, ok bool) {
	if err := json.Unmarshal(raw, &value); err == nil {
		return value, nil, true
	}
	var e oracleEntry
	if err := json.Unmarshal(raw, &e); err != nil || e.Value == nil {
		return "", nil, false
	}
	return *e.Value, e.UntilSlot, true
}

// OracleValueBytes decodes a configured oracle value: 0x followed by hex is raw bytes, anything else
// is UTF-8.
func OracleValueBytes(v string) ([]byte, error) {
	if strings.HasPrefix(v, "0x") {
		return hex.DecodeString(v[2:])
	}
	return []byte(v), nil
}

// OracleDeclaration is the declaration the sequencer writes in a milestone of slot: every configured
// static value still in force at that slot, already canonical; nil when there is none. Entries out of
// bounds or of an unknown shape are left out, as the canonical rule would drop them anyway. The
// entries of nodeConfig, in the same format, apply to the keys the sequencer data does not configure.
func (sd *SequencerData) OracleDeclaration(slot uint32, nodeConfig map[string]json.RawMessage) []byte {
	entries := sd.Oracle
	if len(nodeConfig) > 0 {
		entries = make(map[string]json.RawMessage, len(sd.Oracle)+len(nodeConfig))
		maps.Copy(entries, nodeConfig)
		maps.Copy(entries, sd.Oracle)
	}
	var pairs []oracle.Pair
	for k, raw := range entries {
		v, until, ok := OracleEntryValue(raw)
		if !ok || (until != nil && slot > *until) {
			continue
		}
		b, err := OracleValueBytes(v)
		if err != nil || !oracle.ValidKey([]byte(k)) || !oracle.ValidValue(b) {
			continue
		}
		pairs = append(pairs, oracle.Pair{Key: []byte(k), Value: b})
	}
	return oracle.EncodeDeclaration(pairs)
}

// SetOracleValue sets a static oracle value for key, declared until removed or, with untilSlot, up to
// that slot inclusive. It refuses a key or value the canonical rule would drop.
func (sd *SequencerData) SetOracleValue(key, value string, untilSlot *uint32) error {
	b, err := OracleValueBytes(value)
	if err != nil {
		return fmt.Errorf("oracle value %q: %w", value, err)
	}
	if !oracle.ValidKey([]byte(key)) {
		return fmt.Errorf("oracle key %q: must be 1 to %d printable ASCII characters", key, oracle.MaxKeyLen)
	}
	if !oracle.ValidValue(b) {
		return fmt.Errorf("oracle value of %q: must be 1 to %d bytes, got %d", key, oracle.MaxValueLen, len(b))
	}
	var raw []byte
	if untilSlot == nil {
		raw, err = json.Marshal(value)
	} else {
		raw, err = json.Marshal(oracleEntry{Value: &value, UntilSlot: untilSlot})
	}
	if err != nil {
		return err
	}
	if sd.Oracle == nil {
		sd.Oracle = make(map[string]json.RawMessage)
	}
	sd.Oracle[key] = raw
	return nil
}

// RemoveOracleValue removes the oracle entry of key, of any shape.
func (sd *SequencerData) RemoveOracleValue(key string) {
	delete(sd.Oracle, key)
	if len(sd.Oracle) == 0 {
		sd.Oracle = nil
	}
}

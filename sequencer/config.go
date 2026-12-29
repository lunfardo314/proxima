package sequencer

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"time"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/sequencer/oracle"
	"github.com/lunfardo314/proxima/util/lines"
	"github.com/spf13/viper"
)

type (
	ConfigOptions struct {
		SequencerName string
		Pace          int             // pace in ticks
		MaxTargetTs   base.LedgerTime // for testing
		MaxBranches   int             // for testing
		// DoNotWaitForSyncAtStart, when true, lets the sequencer start WITHOUT waiting
		// for the node to be synced. Default false ⇒ the sequencer waits for sync first,
		// so it never builds milestones on a stale / abandoned lineage (which manufactures
		// forks). It MUST be set for a genesis/bootstrap sequencer on an empty network,
		// which can never become "synced" because it is the one creating the chain.
		// Implied by ForceActivity and Standalone (both inherently bootstrap/dev contexts).
		DoNotWaitForSyncAtStart   bool
		DelayStart                time.Duration
		BacklogTagAlongTTLSlots   int
		BacklogDelegationTTLSlots int
		MilestonesTTLSlots        int
		MaxTagAlongInputs         int // max tag-along inputs per milestone. 0 = accept no tag-along
		TagAlongDrainRate         int // target tag-alongs to drain per slot
		SingleSequencerEnforced   bool
		SeparateLog               bool
		GlobalLogging             bool
		ControllerKeyFile         string // path to keystore file for deferred key loading
		// ForceActivity when true, the sequencer always issues at least a branch and one
		// milestone per slot regardless of pressure level. Used for bootstrap sequencers
		// that must keep producing to maintain network liveness.
		ForceActivity bool
		// DisableThrottle when true, disables tag-along budget throttling entirely.
		// Budget always stays at full (2/3 of consensus). For tests and debugging.
		DisableThrottle bool
		// Standalone when true, bypasses the libp2p connectivity check before
		// submitting milestones. Intended ONLY for single-node dev networks where
		// there are no peers by design. Never enable on a networked sequencer:
		// it would allow building one-sided forks during a network partition.
		Standalone bool
		// ProduceBranches, when true, makes the sequencer issue branch transactions and
		// compete for the branch inflation bonus. Default false: the sequencer never branches.
		// A non-branching sequencer still pursues its other goals — capturing chain inflation,
		// servicing tag-along and delegation freezing, getting its milestones into the ledger
		// state — and relies on other sequencers' branches to carry its milestones into
		// committed state. It keeps raising its coverage only until its own current-slot
		// milestone reaches healthy coverage delta (per the health fraction); from then on it
		// stops folding in other sequencers' coverage via endorsements and only services
		// tag-along / delegation.
		//
		// Branch production is economically-motivated opt-in participation: only a few branches
		// per slot are needed for security and the bonus, and every sequencer branching only
		// adds load and bonus competition without adding security. So branching is NOT the
		// default pattern. The bootstrap sequencer (base.BoostrapSequencerID) always produces
		// branches regardless of this flag, so genesis can advance before other sequencers join.
		ProduceBranches bool
		// NeverLazy, when true, keeps the sequencer out of the lazy mode of library upgrade 9
		// (kb/library_upgrade9.md): it issues all its milestones in every slot, as before the upgrade.
		NeverLazy bool
		// Oracle is what the node config says about oracle values, applied where the sequencer data
		// says nothing (kb/oracle_data.md)
		Oracle oracle.NodeConfig
	}

	ConfigOption func(options *ConfigOptions)
)

const (
	minimumBacklogTagAlongTTLSlots   = 10
	minimumBacklogDelegationTTLSlots = 20
	minimumMilestonesTTLSlots        = 24 // 10
	defaultMaxTagAlongInputs         = 15
	defaultTagAlongDrainRate         = 100 // ~10 TPS per sequencer with 1.024s slots
)

func defaultConfigOptions() *ConfigOptions {
	return &ConfigOptions{
		SequencerName:             "",
		Pace:                      int(ledger.L(base.MaxSlot).TransactionPaceSequencer),
		MaxTargetTs:               base.NilLedgerTime,
		MaxBranches:               math.MaxInt,
		DelayStart:                ledger.SlotDuration(), // to fill up the tippool
		BacklogTagAlongTTLSlots:   minimumBacklogTagAlongTTLSlots,
		BacklogDelegationTTLSlots: minimumBacklogDelegationTTLSlots,
		MilestonesTTLSlots:        minimumMilestonesTTLSlots,
		MaxTagAlongInputs:         defaultMaxTagAlongInputs,
		TagAlongDrainRate:         defaultTagAlongDrainRate,
	}
}

// NewConfigOptions returns the defaults with opts applied in order.
func NewConfigOptions(opts ...ConfigOption) *ConfigOptions {
	cfg := defaultConfigOptions()
	for _, opt := range opts {
		opt(cfg)
	}
	return cfg
}

func paramsFromConfig() ([]ConfigOption, base.ChainID, error) {
	subViper := viper.Sub("sequencer")
	if subViper == nil {
		return nil, base.ChainID{}, nil
	}
	name := subViper.GetString("name")

	if !subViper.GetBool("enable") {
		// will skip
		return nil, base.ChainID{}, nil
	}
	seqID, err := base.ChainIDFromHexString(subViper.GetString("chain_id"))
	if err != nil {
		return nil, base.ChainID{}, fmt.Errorf("StartFromConfig: can't parse sequencer chain ID: %v", err)
	}

	keyFile := subViper.GetString("controller_key_file")
	if keyFile == "" {
		return nil, base.ChainID{}, fmt.Errorf("StartFromConfig: 'controller_key_file' is required in sequencer config")
	}
	if _, err := os.Stat(keyFile); err != nil {
		return nil, base.ChainID{}, fmt.Errorf("StartFromConfig: controller key file '%s': %v", keyFile, err)
	}

	backlogTagAlongTTLSlots := subViper.GetInt("backlog_tag_along_ttl_slots")
	if backlogTagAlongTTLSlots < minimumBacklogTagAlongTTLSlots {
		backlogTagAlongTTLSlots = minimumBacklogTagAlongTTLSlots
	}
	backlogDelegationTTLSlots := subViper.GetInt("backlog_delegation_ttl_slots")
	if backlogDelegationTTLSlots < minimumBacklogDelegationTTLSlots {
		backlogDelegationTTLSlots = minimumBacklogDelegationTTLSlots
	}
	milestonesTTLSlots := subViper.GetInt("milestones_ttl_slots")
	if milestonesTTLSlots < minimumMilestonesTTLSlots {
		milestonesTTLSlots = minimumMilestonesTTLSlots
	}

	cfg := []ConfigOption{
		WithName(name),
		WithPace(subViper.GetInt("pace")),
		WithMaxBranches(subViper.GetInt("max_branches")),
		WithBacklogTagAlongTTLSlots(backlogTagAlongTTLSlots),
		WithBacklogDelegationTTLSlots(backlogDelegationTTLSlots),
		WithMilestonesTTLSlots(milestonesTTLSlots),
		WithTagAlongDrainRate(subViper.GetInt("tag_along_drain_rate")),
		WithSingleSequencerEnforced,
		WithSeparateLog(subViper.GetBool("logging"), subViper.GetBool("global_logging")),
		WithControllerKeyFile(keyFile),
	}
	if subViper.GetBool("do_not_wait_for_sync_at_start") {
		cfg = append(cfg, WithDoNotWaitForSync)
	}
	if subViper.GetBool("force_activity") {
		cfg = append(cfg, WithForceActivity)
	}
	if subViper.GetBool("disable_throttle") {
		cfg = append(cfg, WithDisableThrottle)
	}
	if subViper.GetBool("standalone") {
		cfg = append(cfg, WithStandalone)
	}
	if subViper.GetBool("produce_branches") {
		cfg = append(cfg, WithProduceBranches)
	}
	if subViper.GetBool("never_lazy") {
		cfg = append(cfg, WithNeverLazy)
	}
	var oracleCfg oracle.NodeConfig
	if m := subViper.GetStringMap("oracle"); len(m) > 0 {
		oracleCfg.Values = make(map[string]json.RawMessage, len(m))
		for k, v := range m {
			raw, err := json.Marshal(v)
			if err != nil {
				return nil, base.ChainID{}, fmt.Errorf("StartFromConfig: sequencer.oracle.%s: %v", k, err)
			}
			oracleCfg.Values[k] = raw
		}
	}
	if subViper.IsSet("declare_version") {
		on := subViper.GetBool("declare_version")
		oracleCfg.DeclareVersion = &on
	}
	cfg = append(cfg, WithOracle(oracleCfg))
	// IsSet distinguishes an explicit 0 (accept none) from an absent key (keep the default).
	if subViper.IsSet("max_tag_along_inputs") {
		cfg = append(cfg, WithMaxTagAlongInputs(subViper.GetInt("max_tag_along_inputs")))
	}
	return cfg, seqID, nil
}

// WithOracle sets the configuration of oracle values, applied where the sequencer data says nothing.
func WithOracle(cfg oracle.NodeConfig) ConfigOption {
	return func(o *ConfigOptions) {
		o.Oracle = cfg
	}
}

func WithName(name string) ConfigOption {
	return func(o *ConfigOptions) {
		if len(name) > 6 {
			name = name[:6]
		}
		o.SequencerName = name
	}
}

func WithPace(pace int) ConfigOption {
	return func(o *ConfigOptions) {
		lib := ledger.L(base.MaxSlot)
		if pace < int(lib.TransactionPaceSequencer) {
			pace = int(lib.TransactionPaceSequencer)
		}
		o.Pace = pace
	}
}

func WithDelayStart(delay time.Duration) ConfigOption {
	return func(o *ConfigOptions) {
		o.DelayStart = delay
	}
}

func WithMaxBranches(maxBranches int) ConfigOption {
	return func(o *ConfigOptions) {
		if maxBranches >= 1 {
			o.MaxBranches = maxBranches
		}
	}
}

func WithBacklogTagAlongTTLSlots(slots int) ConfigOption {
	return func(o *ConfigOptions) {
		o.BacklogTagAlongTTLSlots = slots
	}
}

func WithBacklogDelegationTTLSlots(slots int) ConfigOption {
	return func(o *ConfigOptions) {
		o.BacklogDelegationTTLSlots = slots
	}
}

func WithMilestonesTTLSlots(slots int) ConfigOption {
	return func(o *ConfigOptions) {
		o.MilestonesTTLSlots = slots
	}
}

func WithMaxTagAlongInputs(n int) ConfigOption {
	return func(o *ConfigOptions) {
		if n >= 0 {
			o.MaxTagAlongInputs = n
		}
	}
}

func WithTagAlongDrainRate(rate int) ConfigOption {
	return func(o *ConfigOptions) {
		if rate >= 1 {
			o.TagAlongDrainRate = rate
		}
	}
}

func WithDoNotWaitForSync(o *ConfigOptions) {
	o.DoNotWaitForSyncAtStart = true
}

func WithSingleSequencerEnforced(o *ConfigOptions) {
	o.SingleSequencerEnforced = true
}

func WithSeparateLog(yesNo, globalLogging bool) ConfigOption {
	return func(o *ConfigOptions) {
		o.SeparateLog = yesNo
		o.GlobalLogging = globalLogging
	}
}

func WithControllerKeyFile(path string) ConfigOption {
	return func(o *ConfigOptions) {
		o.ControllerKeyFile = path
	}
}

func WithForceActivity(o *ConfigOptions) {
	o.ForceActivity = true
}

func WithDisableThrottle(o *ConfigOptions) {
	o.DisableThrottle = true
}

func WithStandalone(o *ConfigOptions) {
	o.Standalone = true
}

func WithProduceBranches(o *ConfigOptions) {
	o.ProduceBranches = true
}

func WithNeverLazy(o *ConfigOptions) {
	o.NeverLazy = true
}

func (cfg *ConfigOptions) Lines(seqID base.ChainID, controller ledger.SigLock, prefix ...string) *lines.Lines {
	return lines.New(prefix...).
		Add("id: %s", seqID.String()).
		Add("Controller: %s", controller.String()).
		Add("Name: %s", cfg.SequencerName).
		Add("Pace: %d ticks", cfg.Pace).
		Add("MaxTargetTs: %s", cfg.MaxTargetTs.String()).
		Add("MaxSlots: %d", cfg.MaxBranches).
		Add("DelayStart: %v", cfg.DelayStart).
		Add("BacklogTagAlongTTLSlots: %d", cfg.BacklogTagAlongTTLSlots).
		Add("BacklogDelegationTTLSlots: %d", cfg.BacklogDelegationTTLSlots).
		Add("MilestoneTTLSlots: %d", cfg.MilestonesTTLSlots).
		Add("MaxTagAlongInputs: %d", cfg.MaxTagAlongInputs).
		Add("TagAlongDrainRate: %d/slot", cfg.TagAlongDrainRate).
		Add("Separate log: %v", cfg.SeparateLog).
		Add("Copy to the global log: %v", cfg.GlobalLogging).
		Add("Controller key file: %s", cfg.ControllerKeyFile).
		Add("Force activity: %v", cfg.ForceActivity).
		Add("Disable throttle: %v", cfg.DisableThrottle).
		Add("Standalone: %v", cfg.Standalone).
		Add("Produce branches: %v (bootstrap always branches; no effect from library upgrade 9)", cfg.ProduceBranches || seqID == base.BoostrapSequencerID).
		Add("Never lazy: %v", cfg.NeverLazy)
}

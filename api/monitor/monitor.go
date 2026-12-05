// Package monitor serves the state-of-the-network page: a high-level overview
// of where the Proxima ledger and network stand — supply and distribution,
// fair-launch mining progress, and decentralization. Aggregate-only; per-chain
// and per-transaction browsing stay in the chain / DAG explorers.
//
// Prototype for spec 0 (kb/archive/shipped/monitor.md). Values come in three freshness
// tiers and every one of them is served with its own as-of stamp:
//
//	live       — LRB aggregates, mine chain tip, sequencers: computed per request
//	periodic   — the full-state census: collected by a background goroutine
//	historical — the mine chain back-walk: collected by the same goroutine
//
// The handler never traverses the state: it serializes what the collectors
// have already produced, so a slow or failed collector leaves its section
// stale (and visibly so) instead of stalling the page.
package monitor

import (
	"context"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math/bits"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/api/logo"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/freezeburn"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/vrf"
)

//go:embed monitor.html
var monitorHTML []byte

// monitorPage is the page with the logo substituted in: the horizontal lockup
// inlined in the header, where its `currentColor` strokes take the page's ink
// color (the Proxima star keeps the red it names), and the bare mark as a
// data-URI favicon. The lockup carries the name, so the masthead beside it
// only says what the page is.
var monitorPage = logo.Page(monitorHTML, logo.LockupOnLight, logo.MarkOnLight)

// Env is what the monitor needs from the node: the LRB state and branch data
// for the live tier, the txstore for the mine chain back-walk, and the node
// context/logger for the background collector.
type Env interface {
	global.Logging
	StateStore() global.Store
	Ctx() context.Context
	LatestReliableState() (multistate.SugaredStateReader, error)
	GetLatestReliableBranch() *multistate.BranchData
	LatestBranchSlot() uint32
	BranchDataForSlot(slot uint32) []*multistate.BranchData
	TxBytesStore() global.TxBytesStore
	GetConnectivityMatrix() *api.ConnectivityMatrix
	// SubscribeMiningTx delivers every fair-launch mine-chain transit the node
	// accepts, as raw bytes, at arrival time.
	SubscribeMiningTx(fun func(txid base.TransactionID, txBytes []byte) bool)
}

const (
	// censusPeriod is how often the full-state census runs. Deliberately
	// conservative for the prototype: the point of the prototype is to measure
	// what the pass actually costs before choosing a real cadence.
	censusPeriod = 5 * time.Minute
	// mineHistoryDepth is how many mine chain transits are reported, and the
	// sample the mean pace is averaged over.
	mineHistoryDepth = 32
	// mineHistoryMaxSteps bounds the back-walk, which runs past the reported
	// depth to cover the chart window. Each step is one txstore read plus a
	// parse, so this is the cost ceiling of the historical tier. The pace floor
	// bounds transits per slot, so this comfortably covers the chart window
	// even at the minimum pace.
	mineHistoryMaxSteps = 2048
	// mineCountWindow is the span the mined-transaction count covers.
	mineCountWindow = time.Hour
	// mineChartWindow is the span of the difficulty series and of the
	// per-miner reward sums: recent activity, not lifetime holdings.
	mineChartWindow = 6 * time.Hour
	// minePayoutOutputIndex is where mineLock pins the reward output of a
	// transit: the successor mine output is at 0, the payout at 1 and the
	// tag-along fee at 2.
	minePayoutOutputIndex = 1
	// topN is how many biggest accounts are reported.
	topN = 20
	// topSequencers is how many sequencers are listed, top of the rating first.
	topSequencers = 200
	// listedSequencerSlots is how many slots before the LRB a sequencer's chain
	// output may be and still be listed. The counts cover every sequencer output.
	listedSequencerSlots = 100
	// activeSequencerSlots is how many slots before the LRB a sequencer's chain
	// output in the LRB state may be and still count as active.
	activeSequencerSlots = 30
	// participationSlots is the window, in slots before the LRB, over which a
	// sequencer's missed slots are counted: about an hour.
	participationSlots = 360
	// participationMaxSteps bounds the back-walk of one sequencer chain, one
	// txstore read and parse per milestone: far above what a sequencer pace allows
	// in the window, so it only stops a chain that is not a real sequencer.
	participationMaxSteps = 100_000
	// contestWindowSlots is how far back observed transits stay in the contest
	// window. Wide enough to hold several transits at any plausible pace, short
	// enough that "who is mining right now" means it.
	contestWindowSlots = 120
	// maxObservations caps the contest window. The mine-transit shape is
	// forgeable, so the arrival rate is not bounded by the mining pace: this is
	// what keeps a flood of forgeries from growing the window without limit.
	maxObservations = 512
)

// Monitor holds the asynchronously collected sections. The live section is not
// held here — it is cheap enough to compute per request.
type Monitor struct {
	env     Env
	mutex   sync.RWMutex
	census  *censusSection
	mineHis *mineHistorySection
	// participation is the missed-slot count per sequencer, from the collector
	participation *seqParticipation
	// observed is the contest window: mine-chain transits seen on the wire,
	// newest last. Written by the stream subscription, read per request.
	observed []mineObservation
	// uptime keeps the per-branch lookups of the sequencers' uptime
	uptime *api.UptimeCounter
}

// mineObservation is one transit seen on the mining stream. Transits that lost
// the race are here and nowhere else — the mine chain in the state records only
// the winners — which is what makes the number of competing miners knowable.
type mineObservation struct {
	slot        uint32
	miner       string // controller of the minted output, hex
	difficulty  uint64 // B carried by the successor
	predecessor base.OutputID
	verified    bool // proof of work checked against the predecessor
	when        time.Time
}

// Register wires the monitor page and its JSON endpoint, and starts the
// background collector.
func Register(addHandler func(string, func(http.ResponseWriter, *http.Request)), env Env) *Monitor {
	m := &Monitor{env: env, uptime: api.NewUptimeCounter()}
	addHandler(api.PathMonitor, servePage)
	addHandler(api.PathMonitorData, m.serveData)
	env.SubscribeMiningTx(m.observeMiningTx)
	go m.collectLoop()
	return m
}

func servePage(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(monitorPage)
}

// errNoLRB is returned while the node has no latest reliable branch yet — the
// monitor has nothing to report until it does.
var errNoLRB = errors.New("no LRB available (node still syncing)")

// ---------------------------------------------------------------- JSON shapes

type response struct {
	api.Error
	Live    *liveSection        `json:"live,omitempty"`
	Census  *censusSection      `json:"census,omitempty"`
	MineHis *mineHistorySection `json:"mine_history,omitempty"`
}

// asOf stamps every collected section: the ledger slot it reflects, the wall
// clock when it was produced, and how long producing it took. The page renders
// the age from this rather than assuming any refresh rate.
type asOf struct {
	Slot       uint32 `json:"slot"`
	Unix       int64  `json:"unix"`
	DurationMs int64  `json:"duration_ms"`
}

type liveSection struct {
	AsOf asOf `json:"as_of"`

	// ledger
	LRBID       string `json:"lrbid"`
	LRBDashed   string `json:"lrb_dashed"`
	LRBSlot     uint32 `json:"lrb_slot"`
	CurrentSlot uint32 `json:"current_slot"`
	SlotsBehind uint32 `json:"slots_behind"`

	InitialSupply uint64 `json:"initial_supply"`
	Supply        uint64 `json:"supply"`
	// Burned is what library upgrade 8 took out of the supply at BurnedSlot: the funds frozen
	// after the 2026-11-17 exploit. Zero before the slot.
	Burned              uint64 `json:"burned"`
	BurnedSlot          uint32 `json:"burned_slot"`
	TotalCoverage       uint64 `json:"total_coverage"`
	CoverageDelta       uint64 `json:"coverage_delta"`
	FrozenCoverage      uint64 `json:"frozen_coverage"`
	SlotInflation       uint64 `json:"slot_inflation"`
	BranchInflationBase uint64 `json:"branch_inflation_base"`

	NumConfirmedTransactions uint32 `json:"num_confirmed_transactions"`
	NumSeqTransactions       uint32 `json:"num_seq_transactions"`
	NumSeq                   uint32 `json:"num_seq"`

	// health: the branch is healthy while coverage delta >= fraction * supply
	HealthyNumerator   uint64 `json:"healthy_numerator"`
	HealthyDenominator uint64 `json:"healthy_denominator"`
	Healthy            bool   `json:"healthy"`
	// HealthyCoverageNeeded is the coverage delta the healthy threshold demands
	// at this supply — the yardstick the decentralization metric is stated
	// against.
	HealthyCoverageNeeded uint64 `json:"healthy_coverage_needed"`

	// AnnualChainInflationCap and AnnualBranchBonusCap are the ceiling on the
	// inflation of the current supply over the year following the current slot:
	// the most chain inflation a fixed amount can earn, plus the largest branch
	// bonus every slot of that year could pay. Mined emission is not inflation
	// of the existing supply and is excluded.
	AnnualChainInflationCap uint64  `json:"annual_chain_inflation_cap"`
	AnnualBranchBonusCap    uint64  `json:"annual_branch_bonus_cap"`
	AnnualInflationCapRate  float64 `json:"annual_inflation_cap_rate"`

	Node       nodeBuild       `json:"node"`
	Ledger     ledgerConstants `json:"ledger"`
	FairLaunch fairLaunchLive  `json:"fair_launch"`
	Network    networkLive     `json:"network"`
}

// nodeBuild identifies the software serving the page: the version and the
// commit it was built from. Commit fields are "N/A" for a build without VCS
// information.
type nodeBuild struct {
	Version    string `json:"version"`
	CommitHash string `json:"commit_hash"`
	CommitTime string `json:"commit_time"`
}

// ledgerConstants identifies the ledger and its clock: what a slot is worth in
// wall-clock time, when slot 0 was, and which library version is in force.
// Fixed for the life of the ledger except the library hash, which changes at an
// upgrade slot.
type ledgerConstants struct {
	GenesisTimeUnix    int64   `json:"genesis_time_unix"`
	Description        string  `json:"description"`
	TicksPerSlot       uint64  `json:"ticks_per_slot"`
	TickDurationMs     float64 `json:"tick_duration_ms"`
	SlotDurationMs     int64   `json:"slot_duration_ms"`
	TokenName          string  `json:"token_name"`
	MotesPerToken      uint64  `json:"motes_per_token"`
	LibraryHash        string  `json:"library_hash"`
	LibraryUpgradeSlot uint32  `json:"library_upgrade_slot"`
	// Libraries is the newest library the node holds, applying from its slot whether
	// or not that slot has come, and the one before it, if any. Newer than the two
	// fields above, which a page served by an older node still relies on.
	Libraries []libraryVersion `json:"libraries,omitempty"`
}

// libraryVersion is one library of the upgrade chain and the slot it applies from
type libraryVersion struct {
	Hash      string `json:"hash"`
	SinceSlot uint32 `json:"since_slot"`
}

// fairLaunchLive is the state of the fair launch: emission read off the single
// mine chain output in the LRB, plus what the mining stream says about the
// contest for the next transit.
type fairLaunchLive struct {
	Present           bool   `json:"present"` // false if the mine chain is absent from this state
	MinedTransactions uint64 `json:"mined_transactions"`
	// MinedAmount is R_init - R, read off the mine lock's own remaining counter.
	// That counter is what the lock enforces, so it is the authoritative record
	// of how much has been emitted — preferred over multiplying the chain's
	// transition counter by A, which only agrees if every transition minted.
	MinedAmount  uint64 `json:"mined_amount"`
	Remaining    uint64 `json:"remaining"`     // R, still mintable
	MintableInit uint64 `json:"mintable_init"` // R_init, the whole mintable budget
	Ceiling      uint64 `json:"ceiling"`       // T = I + R_init
	Difficulty   uint64 `json:"difficulty"`    // B, current
	LastTxSlot   uint32 `json:"last_txslot"`   // slot of the latest transit

	// constants
	// Amount is A at the latest transit's slot. A is not constant: it is flat at
	// AmountBase up to RampStartSlot, then grows by AmountPerSlot each slot.
	Amount        uint64 `json:"amount"`
	AmountBase    uint64 `json:"amount_base"`
	RampStartSlot uint32 `json:"ramp_start_slot"`
	AmountPerSlot uint64 `json:"amount_per_slot"`
	MinPace       uint64 `json:"min_pace"`
	HardenAfter   uint64 `json:"harden_after"`
	// TargetPace is the pace the asymmetric retarget settles at, (k+1)/k slots
	// per transit for k full slots per harden; what the projections use until
	// there is history.
	TargetPace      float64 `json:"target_pace"`
	FloorDifficulty uint64  `json:"floor_difficulty"`
	MaxDifficulty   uint64  `json:"max_difficulty"`

	// Contest is what the mining stream says about the race for the next
	// transit. Absent until a transit is observed.
	Contest *mineContest `json:"contest,omitempty"`

	// BootstrapCapital is what the fair launch has to overtake: the genesis
	// supply plus the most chain inflation it could have earned since. Taken as
	// a cap, so its growth per slot is constant — the genesis rate — which is
	// what makes the milestone projections a straight line intersection.
	BootstrapCapital uint64  `json:"bootstrap_capital"`
	BootstrapPerSlot uint64  `json:"bootstrap_per_slot"`
	BootstrapShare   float64 `json:"bootstrap_share"`
	MinedShare       float64 `json:"mined_share"`
}

// mineContest is derived from the mining stream: the transits the node saw
// offered, winners and losers alike. The state holds only winners, so this is
// the only place the number of miners actually competing shows up.
type mineContest struct {
	// CompetingMiners is the number of distinct miners whose transits passed
	// the proof-of-work check within the window.
	CompetingMiners int `json:"competing_miners"`
	// Difficulty is B carried by the most recent verified transit — the live
	// reading, ahead of what the confirmed mine chain shows.
	Difficulty uint64 `json:"difficulty"`
	// Submissions is how many verified transits arrived in the window, and
	// MaxRacingSamePredecessor how many of them raced for the same
	// predecessor: 1 means no contest, higher means real competition.
	Submissions              int `json:"submissions"`
	MaxRacingSamePredecessor int `json:"max_racing_same_predecessor"`
	// Rejected counts arrivals that claimed to be mine transits but failed the
	// check. The shape is forgeable, so this is expected to be non-zero on a
	// public network and is shown rather than hidden.
	Rejected     int   `json:"rejected"`
	WindowSlots  int   `json:"window_slots"`
	LastSeenUnix int64 `json:"last_seen_unix,omitempty"`
}

type networkLive struct {
	NumSequencers       int    `json:"num_sequencers"`
	NumSequencersActive int    `json:"num_sequencers_active"`
	TotalOnSequencers   uint64 `json:"total_on_sequencers"`
	ActiveOnSequencers  uint64 `json:"active_on_sequencers"`
	NumDelegations      int    `json:"num_delegations"`
	DelegatedCapital    uint64 `json:"delegated_capital"`

	// nodes: what this node has evidence of, never a census of what exists.
	// NumNodesKnown is every node name in the connectivity map, NumNodes only
	// those sharing their own connectivity record; MedianPeers is the median
	// of the peer counts those records list.
	NumNodesKnown     int     `json:"num_nodes_known"`
	NumNodes          int     `json:"num_nodes"`
	NumNodesSequencer int     `json:"num_nodes_sequencer"`
	MedianPeers       float64 `json:"median_peers"`
	NodesCapturedUnix int64   `json:"nodes_captured_unix"`

	// SequencersToStop is the smallest number of sequencers whose removal (by
	// descending branch coverage delta) drops the remaining coverage delta
	// below the healthy threshold. 0 when the branch is already unhealthy.
	//
	// The subtraction is a proxy, not an identity: competing branches each
	// cover the whole slot, so per-sequencer coverage deltas do not partition
	// the branch's. It ranks sequencers by consensus weight and answers "how
	// few of the heaviest" — which weight to rank by is still open.
	SequencersToStop int     `json:"sequencers_to_stop"`
	TopOneShare      float64 `json:"top_one_share"`
	TopThreeShare    float64 `json:"top_three_share"`

	Sequencers []sequencerRow `json:"sequencers"`
}

type sequencerRow struct {
	ChainID string `json:"chain_id"`
	Name    string `json:"name"`
	Balance uint64 `json:"balance"`
	// Frozen is the frozen coverage the sequencer output carries, the delegations frozen to it.
	// Balance plus Frozen is the sequencing capital, the amount its chain inflation is computed on.
	Frozen uint64 `json:"frozen"`
	// CutPromille is the sequencer's cut of its delegations' inflation; Greedy its greedy flag.
	CutPromille    uint16 `json:"cut_promille"`
	Greedy         bool   `json:"greedy,omitempty"`
	NumDelegations int    `json:"num_delegations"`
	LastActiveSlot uint32 `json:"last_active_slot"`
	Active         bool   `json:"active"`
	// MissedSlots of the last ParticipationSlots slots carry no milestone of the sequencer
	// settled in the LRB: in them it neither took part in consensus nor earned chain
	// inflation. Absent when the collector could not walk the chain that far back.
	MissedSlots        *int `json:"missed_slots,omitempty"`
	ParticipationSlots int  `json:"participation_slots,omitempty"`
	// Bootstrap: the last settled milestone is a bootstrap transaction, so the
	// sequencer is not active however recent it is
	Bootstrap bool `json:"bootstrap,omitempty"`
	// CoverageDelta is this sequencer's branch coverage delta in the last
	// settled slot; nil when it produced no branch there.
	CoverageDelta *uint64 `json:"coverage_delta,omitempty"`
	// Rating is the sequencer's place in the delegation rating, the one a
	// wallet draws a random delegation target by; nil when not rated. The
	// list is in draw order, the unrated after the rated.
	Rating *api.SequencerRating `json:"rating,omitempty"`
	// MaxFrozen is the sequencer's bound on its frozen coverage, nil when
	// unlimited; a sequencer with no room under it is not rated
	MaxFrozen *uint64 `json:"max_frozen,omitempty"`
	// MaxFrozenDelegations is the sequencer's per-epoch freeze cap, nil when it
	// keeps the default; at 0 it is not rated
	MaxFrozenDelegations *uint32 `json:"max_frozen_delegations,omitempty"`
}

// censusSection is the periodic full-state pass: everything that needs the
// output itself parsed. Accounts are counted as distinct controllers
// (index-values entry 0), never as outputs.
//
// The UTXO set is partitioned three ways and the counts are exhaustive:
// chained, non-chained under a plain signature lock, and non-chained under any
// other (conditional) lock.
//
// Even the plain counts belong here rather than being answered per request: the
// trie keeps no maintained per-node counts, so counting anything at all means
// walking the whole state.
type censusSection struct {
	AsOf asOf `json:"as_of"`

	NumUTXOs       int `json:"num_utxos"`
	NumControllers int `json:"num_controllers"`
	NumChained     int `json:"num_chained"`
	NumSigLock     int `json:"num_siglock"`
	NumConditional int `json:"num_conditional"`

	TotalBalance      uint64 `json:"total_balance"`
	OnChainBalance    uint64 `json:"on_chain_balance"`
	NonChainedBalance uint64 `json:"non_chained_balance"`
	// IdleCapital earns nothing, the same total the holders browser reports:
	// IdleSigLock plus IdleDelegations (multistate.IdleClassOf)
	IdleCapital     uint64 `json:"idle_capital"`
	IdleSigLock     uint64 `json:"idle_siglock"`
	IdleDelegations uint64 `json:"idle_delegations"`
	// IdleDelegationTargets breaks IdleDelegations down by target, largest first:
	// the masters of these delegations have to act
	IdleDelegationTargets []idleTargetRow `json:"idle_delegation_targets"`
	// delegations between two freezes, not idle: in the safe revocation window,
	// or unfrozen for less than an epoch
	DelegationsInWindow       uint64 `json:"delegations_in_window"`
	DelegationsAwaitingFreeze uint64 `json:"delegations_awaiting_freeze"`

	Classes []classRow `json:"classes"`
}

type idleTargetRow struct {
	Target         string `json:"target"`
	NumDelegations int    `json:"num_delegations"`
	Balance        uint64 `json:"balance"`
}

type classRow struct {
	Class         string  `json:"class"`
	NumUTXOs      int     `json:"num_utxos"`
	Balance       uint64  `json:"balance"`
	ShareOfSupply float64 `json:"share_of_supply"`
}

// mineHistorySection is the mine chain back-walk: the observed pace and
// difficulty over the most recent transits, which the state alone cannot show
// (it holds only the tip).
type mineHistorySection struct {
	AsOf asOf `json:"as_of"`

	Transits []mineTransit `json:"transits"` // newest first, capped at mineHistoryDepth
	// Depth is how many transits are reported, MeanPace their mean slot gap and
	// PaceWindow how many gaps that mean is taken over.
	Depth      int     `json:"depth"`
	MeanPace   float64 `json:"mean_pace"`
	PaceWindow int     `json:"pace_window"`
	NumMiners  int     `json:"num_miners"`
	// MinedLastHour counts the transits settled within WindowSlots of the slot
	// the walk started from. The walk continues past the reported depth to
	// cover the window, so this is not limited by Depth.
	MinedLastHour int `json:"mined_last_hour"`
	WindowSlots   int `json:"window_slots"`
	// Series is the carried difficulty of every transit within ChartWindowSlots
	// of the walk start, newest first. Over the same span ChartTransits counts the
	// transits, PaidOut sums their rewards and NumMiners counts the distinct miners.
	Series           []mineSample `json:"series"`
	ChartTransits    int          `json:"chart_transits"`
	PaidOut          uint64       `json:"paid_out"`
	ChartWindowSlots int          `json:"chart_window_slots"`
	// TruncatedBy is set when the walk stopped early, naming the reason.
	TruncatedBy string `json:"truncated_by,omitempty"`
}

type mineTransit struct {
	Slot       uint32 `json:"slot"`
	Pace       int    `json:"pace"` // slots since the predecessor transit; 0 for the oldest walked
	Difficulty uint64 `json:"difficulty"`
	Miner      string `json:"miner"` // holder ID the reward was paid to, hex
}

type mineSample struct {
	Slot       uint32 `json:"slot"`
	Difficulty uint64 `json:"difficulty"`
}

// ---------------------------------------------------------------- handler

func (m *Monitor) serveData(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	var resp response
	err := util.CatchPanicOrError(func() error {
		live, err := m.collectLive()
		if err != nil {
			return err
		}
		resp.Live = live
		return nil
	})
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	m.mutex.RLock()
	resp.Census, resp.MineHis = m.census, m.mineHis
	m.mutex.RUnlock()

	respBin, err := json.MarshalIndent(&resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	_, _ = w.Write(respBin)
}

// ---------------------------------------------------------------- live tier

func (m *Monitor) collectLive() (*liveSection, error) {
	start := time.Now()
	br := m.env.GetLatestReliableBranch()
	if br == nil {
		return nil, errNoLRB
	}
	rdr, err := m.env.LatestReliableState()
	if err != nil {
		return nil, err
	}

	lrbTxid := br.TxID()
	lrbSlot := br.Slot()
	lib := ledger.L(base.MaxSlot)
	frac := global.FractionHealthyBranchAt(lrbSlot)

	ret := &liveSection{
		LRBID:                    lrbTxid.StringHex(),
		LRBDashed:                lrbTxid.String(),
		LRBSlot:                  lrbSlot,
		CurrentSlot:              ledger.SlotNow(),
		InitialSupply:            lib.Constants.InitialSupply,
		Supply:                   br.Supply,
		TotalCoverage:            br.TotalCoverage,
		CoverageDelta:            br.CoverageDelta,
		FrozenCoverage:           br.FrozenCoverage,
		SlotInflation:            br.SlotInflation,
		BranchInflationBase:      lib.BranchInflationBonusBase(lrbSlot),
		NumConfirmedTransactions: br.NumConfirmedTransactions,
		NumSeqTransactions:       br.NumSeqTransactions,
		NumSeq:                   br.NumSeq,
		HealthyNumerator:         uint64(frac.Numerator),
		HealthyDenominator:       uint64(frac.Denominator),
		Healthy:                  br.IsHealthy(),
		HealthyCoverageNeeded:    br.Supply / uint64(frac.Denominator) * uint64(frac.Numerator),
		Node:                     nodeBuild{Version: global.Version, CommitHash: global.CommitHash, CommitTime: global.CommitTime},
		Ledger:                   ledgerHeader(lib),
	}
	if ret.CurrentSlot > lrbSlot {
		ret.SlotsBehind = ret.CurrentSlot - lrbSlot
	}
	if s, ok := freezeburn.BurnSlot(); ok && lrbSlot >= s {
		ret.Burned, ret.BurnedSlot = freezeburn.BurnedAmount(), s
	}
	fillInflationCap(ret, lib)

	// One chain walk feeds both the mining tip and the network section: the
	// mine chain, the sequencers, and the delegations pointing at them.
	if err = m.walkChains(rdr, lib, br, ret); err != nil {
		return nil, err
	}
	ret.FairLaunch.Contest = m.contest(lrbSlot)
	m.fillNetworkAggregates(ret, lrbSlot)

	ret.AsOf = asOf{Slot: lrbSlot, Unix: time.Now().Unix(), DurationMs: time.Since(start).Milliseconds()}
	return ret, nil
}

// fillInflationCap projects the inflation ceiling for the year ahead. Both
// components are upper bounds nothing can exceed: chain inflation is what the
// whole supply would earn if every token sat on a chain inflated at every slot,
// and the branch bonus is the base — the maximum the VRF draw can reach — taken
// once per slot. The bonus base is read at the starting slot, which is exact
// while it stays flat over the year.
func fillInflationCap(ret *liveSection, lib *ledger.Library) {
	slotsPerYear := uint32(lib.SlotsPerYear())
	ret.AnnualChainInflationCap = lib.ChainInflationMultiStep(ret.Supply, ret.CurrentSlot, slotsPerYear)
	ret.AnnualBranchBonusCap = lib.BranchInflationBonusBase(ret.CurrentSlot) * uint64(slotsPerYear)
	if ret.Supply > 0 {
		ret.AnnualInflationCapRate = float64(ret.AnnualChainInflationCap+ret.AnnualBranchBonusCap) / float64(ret.Supply)
	}
}

// ledgerHeader reports the ledger clock and the library in force. Clock values
// come from the genesis library: they are immutable, and all ledger-time
// conversion is defined against them.
func ledgerHeader(lib *ledger.Library) ledgerConstants {
	gen := ledger.L(0)
	ret := ledgerConstants{
		GenesisTimeUnix: gen.GenesisTime().Unix(),
		Description:     gen.Description,
		TicksPerSlot:    gen.TicksPerSlot,
		TickDurationMs:  float64(gen.TickDuration) / float64(time.Millisecond),
		SlotDurationMs:  ledger.SlotDuration().Milliseconds(),
		TokenName:       base.BaseTokenName,
		MotesPerToken:   base.PROX,
		LibraryHash:     hex.EncodeToString(lib.Constants.Hash[:]),
	}
	if ucd := lib.UpgradeChainData(); ucd != nil {
		ret.LibraryUpgradeSlot = ucd.UpgradeSlot
	}
	for l := ledger.L(base.MaxSlot); len(ret.Libraries) < 2; {
		ucd := l.UpgradeChainData()
		if ucd == nil {
			break
		}
		ret.Libraries = append(ret.Libraries, libraryVersion{Hash: hex.EncodeToString(l.Constants.Hash[:]), SinceSlot: ucd.UpgradeSlot})
		if ucd.UpgradeSlot == 0 {
			break
		}
		l = ledger.L(ucd.PrevUpgradeSlot)
	}
	return ret
}

// walkChains collects the mine chain tip, every sequencer and every delegation
// in one pass over the chain tips.
func (m *Monitor) walkChains(rdr multistate.SugaredStateReader, lib *ledger.Library, br *multistate.BranchData, ret *liveSection) error {
	// delegations per target sequencer, resolved after the walk
	delegationsTo := make(map[base.ChainID]int)
	seqRows := make(map[base.ChainID]*sequencerRow)
	var candidates []txbuildercore.SequencerCandidate

	err := rdr.IterateChainedOutputs(func(o ledger.OutputWithChainID) bool {
		if o.ChainID == base.MineChainID {
			fillMining(&ret.FairLaunch, &o, lib)
			return true
		}
		if seqBytes, err := o.Output.ConstraintAt(ledger.SequencerConstraintFixedIndex); err == nil && len(seqBytes) > 0 {
			if _, err = ledger.SequencerConstraintFromBytesWithLib(seqBytes, lib); err == nil {
				row := &sequencerRow{
					ChainID:        o.ChainID.StringHex(),
					Balance:        o.Output.TokenBalance(),
					LastActiveSlot: o.ID.Slot(),
				}
				if frozen := o.Output.FrozenCoverage(0); frozen > 0 {
					row.Frozen = uint64(frozen)
				}
				if sd, err := ledger.ParseSequencerData(o.Output); err == nil {
					row.Name = sd.Name()
					row.CutPromille = sd.InflationProfitMarginPromille()
					row.Greedy = sd.IsGreedy()
				}
				row.Bootstrap = api.ProducedByBootstrapTx(m.env.TxBytesStore(), o.ID)
				seqRows[o.ChainID] = row
				c := api.SequencerCandidate(o.ChainID, &o.OutputWithID, &o.ChainConstraint)
				c.Bootstrap = row.Bootstrap
				row.MaxFrozen = c.MaxFrozen
				row.MaxFrozenDelegations = c.MaxFrozenDelegations
				candidates = append(candidates, c)
				return true
			}
		}
		if dOut, ok := ledger.DelegationOutputFromOutputWithChainIDWithLib(&o, lib); ok {
			delegationsTo[dOut.Target]++
			ret.Network.NumDelegations++
			ret.Network.DelegatedCapital += o.Output.TokenBalance()
		}
		return true
	})
	if err != nil {
		return err
	}

	// per-sequencer branch coverage delta from the last settled slot (the slot
	// before the latest one carrying any branch, so competing branches are all
	// present) — the same source the chain explorer uses.
	if latest := m.env.LatestBranchSlot(); latest > 1 {
		for _, bd := range m.env.BranchDataForSlot(latest - 1) {
			row, ok := seqRows[bd.SequencerID]
			if !ok {
				continue
			}
			if row.CoverageDelta == nil || *row.CoverageDelta < bd.CoverageDelta {
				cd := bd.CoverageDelta
				row.CoverageDelta = &cd
			}
		}
	}

	lrbSlot := br.Slot()
	seqIDs := make([]base.ChainID, 0, len(seqRows))
	for id := range seqRows {
		seqIDs = append(seqIDs, id)
	}
	uptime := m.uptime.Count(m.env.StateStore(), br, seqIDs)
	for i := range candidates {
		candidates[i].Uptime = uptime[candidates[i].ID]
		candidates[i].C1 = txbuildercore.LotteryC1(br.Supply)
	}
	ratings := api.DelegationRatings(candidates, lrbSlot)
	m.mutex.RLock()
	participation := m.participation
	m.mutex.RUnlock()
	for chainID, row := range seqRows {
		if participation != nil {
			if missed, ok := participation.missed[chainID]; ok {
				row.MissedSlots, row.ParticipationSlots = &missed, participation.windowSlots
			}
		}
		row.NumDelegations = delegationsTo[chainID]
		row.Active = !row.Bootstrap && lrbSlot < row.LastActiveSlot+activeSequencerSlots
		if r, ok := ratings[chainID]; ok {
			row.Rating = &r
		}
		ret.Network.Sequencers = append(ret.Network.Sequencers, *row)
	}
	if ret.FairLaunch.Present {
		fl := &ret.FairLaunch
		// bootstrap capital: genesis plus the ceiling on the chain inflation it
		// could have earned from slot 0 to here
		fl.BootstrapCapital = ret.InitialSupply + lib.ChainInflationMultiStep(ret.InitialSupply, 0, lrbSlot)
		fl.BootstrapPerSlot = lib.ChainInflationOneSlot(ret.InitialSupply, 0)
		if ret.Supply > 0 {
			fl.MinedShare = float64(fl.MinedAmount) / float64(ret.Supply)
			fl.BootstrapShare = float64(fl.BootstrapCapital) / float64(ret.Supply)
		}
	}
	return nil
}

func fillMining(mn *fairLaunchLive, o *ledger.OutputWithChainID, lib *ledger.Library) {
	lockBytes, err := o.Output.ConstraintAt(ledger.ConstraintIndexLock)
	if err != nil {
		return
	}
	ml, err := ledger.MineLockFromBytesWithLib(lockBytes, lib)
	if err != nil {
		return
	}
	c := lib.Constants
	rInit := c.MineRemainingInit
	var mined uint64
	if rInit > ml.R {
		mined = rInit - ml.R
	}
	*mn = fairLaunchLive{
		Present:           true,
		MinedTransactions: o.ChainConstraint.TransitionCounter,
		MinedAmount:       mined,
		Remaining:         ml.R,
		MintableInit:      rInit,
		Ceiling:           c.InitialSupply + rInit,
		Difficulty:        ml.B,
		LastTxSlot:        o.ID.Slot(),
		Amount:            c.MineAmountAtSlot(o.ID.Slot()),
		AmountBase:        c.MineAmountBase,
		RampStartSlot:     c.MineRampStartSlot,
		AmountPerSlot:     c.MineAmountPerSlot,
		MinPace:           c.MineMinPace,
		HardenAfter:       c.MineHardenAfter,
		TargetPace:        float64(c.MineHardenAfter+1) / float64(c.MineHardenAfter),
		FloorDifficulty:   c.MineFloorDifficulty,
		MaxDifficulty:     c.MineMaxDifficulty,
	}
}

// fillNetworkAggregates derives the totals and the decentralization figures
// from the collected sequencer rows, and orders the rows for the page by
// sequencing capital, largest first.
func (m *Monitor) fillNetworkAggregates(ret *liveSection, lrbSlot uint32) {
	nw := &ret.Network
	sort.Slice(nw.Sequencers, func(i, j int) bool {
		ci := nw.Sequencers[i].Balance + nw.Sequencers[i].Frozen
		cj := nw.Sequencers[j].Balance + nw.Sequencers[j].Frozen
		if ci != cj {
			return ci > cj
		}
		return nw.Sequencers[i].ChainID < nw.Sequencers[j].ChainID
	})
	nw.NumSequencers = len(nw.Sequencers)
	for i := range nw.Sequencers {
		nw.TotalOnSequencers += nw.Sequencers[i].Balance
		if nw.Sequencers[i].Active {
			nw.NumSequencersActive++
			nw.ActiveOnSequencers += nw.Sequencers[i].Balance
		}
	}

	// Consensus weight = branch coverage delta share in the last settled slot;
	// remove sequencers heaviest-first until what remains can no longer meet
	// the healthy threshold. See the field comment on the proxy this makes.
	// Over every sequencer, not only the ones the page lists.
	weights := make([]uint64, 0, len(nw.Sequencers))
	var totalWeight uint64
	for i := range nw.Sequencers {
		if cd := nw.Sequencers[i].CoverageDelta; cd != nil {
			weights = append(weights, *cd)
			totalWeight += *cd
		}
	}
	listed := nw.Sequencers[:0]
	for _, s := range nw.Sequencers {
		if lrbSlot <= s.LastActiveSlot+listedSequencerSlots {
			listed = append(listed, s)
		}
	}
	nw.Sequencers = listed
	if len(nw.Sequencers) > topSequencers {
		nw.Sequencers = nw.Sequencers[:topSequencers]
	}
	sort.Slice(weights, func(i, j int) bool { return weights[i] > weights[j] })
	if totalWeight > 0 {
		nw.TopOneShare = float64(weights[0]) / float64(totalWeight)
		var top3 uint64
		for i := 0; i < len(weights) && i < 3; i++ {
			top3 += weights[i]
		}
		nw.TopThreeShare = float64(top3) / float64(totalWeight)

		remaining := ret.CoverageDelta
		for _, w := range weights {
			if !global.IsHealthyBranchAt(lrbSlot, remaining, ret.Supply) {
				break
			}
			if w > remaining {
				w = remaining
			}
			remaining -= w
			nw.SequencersToStop++
		}
	}

	if cm := m.env.GetConnectivityMatrix(); cm != nil {
		nw.NodesCapturedUnix = cm.CapturedAt / int64(time.Second)
		nw.NumNodesKnown = len(cm.Nodes)
		nw.NumNodes, nw.NumNodesSequencer, nw.MedianPeers = nodeCounts(cm)
	}
}

// nodeCounts counts the nodes that share their own connectivity record, those
// of them running a sequencer, and the median number of peers they list. A
// name seen only as another node's peer is not counted: nothing is known of it.
func nodeCounts(cm *api.ConnectivityMatrix) (numNodes, numSequencer int, medianPeers float64) {
	peers := make([]int, 0, len(cm.NumPeers))
	for i, np := range cm.NumPeers {
		if np < 0 {
			continue
		}
		peers = append(peers, np)
		if i < len(cm.Contribution) && cm.Contribution[i] > 0 {
			numSequencer++
		}
	}
	if len(peers) == 0 {
		return 0, 0, 0
	}
	sort.Ints(peers)
	mid := len(peers) / 2
	medianPeers = float64(peers[mid])
	if len(peers)%2 == 0 {
		medianPeers = float64(peers[mid-1]+peers[mid]) / 2
	}
	return len(peers), numSequencer, medianPeers
}

// ------------------------------------------------------------- mining stream

// observeMiningTx folds one streamed transit into the contest window. It runs
// on the node's event dispatch, so it stays cheap: a parse, one predecessor
// lookup and one work check.
//
// The node relays transits without constraint-validating them, so the proof of
// work is unchecked and the mine-transit shape is forgeable. Counting miners
// off unverified arrivals would let anyone inflate the figure, so the work is
// checked here against the predecessor the transit spends; only transits that
// pass are counted as competitors.
func (m *Monitor) observeMiningTx(txid base.TransactionID, txBytes []byte) bool {
	obs := mineObservation{slot: txid.Slot(), when: time.Now()}

	err := util.CatchPanicOrError(func() error {
		tx, err := transaction.Parse(txBytes)
		if err != nil {
			return err
		}
		succ, err := tx.ProducedOutputAt(0)
		if err != nil {
			return err
		}
		cc := succ.ChainConstraint()
		if cc == nil || cc.ChainID != base.MineChainID {
			return errNotMineTransit
		}
		lib := ledger.L(base.MaxSlot)
		ml, err := ledger.MineLockFromBytesWithLib(succ.MustAt(int(ledger.ConstraintIndexLock)), lib)
		if err != nil {
			return err
		}
		obs.difficulty = ml.B
		if obs.predecessor, err = tx.InputAt(cc.PredecessorInputIndex); err != nil {
			return err
		}
		obs.miner = minerOf(tx, 0)
		obs.verified = m.checkMineWork(tx, obs.predecessor, txid.Slot(), lib)
		return nil
	})
	if err != nil {
		obs.verified = false
	}

	m.mutex.Lock()
	m.observed = append(m.observed, obs)
	if len(m.observed) > maxObservations {
		m.observed = m.observed[len(m.observed)-maxObservations:]
	}
	m.mutex.Unlock()
	return true
}

// errNotMineTransit marks an arrival that claims the mine-transit shape but
// does not build on the mine chain.
var errNotMineTransit = errors.New("not a mine chain transit")

// checkMineWork verifies the transit's proof of work against the difficulty its
// predecessor demands at this pace. From library upgrade 6 the work is the
// transaction ID, its last 8 bytes needing the required trailing zero bits;
// before, the VRF proof carried in the mine input's lock unlock parameters must
// verify under the transaction signer's key over predecessor || slot || nonce,
// and its output must have them. The predecessor is resolved from the txstore
// (streamed transits are persisted before the event) or, for the confirmed tip,
// from the LRB state.
func (m *Monitor) checkMineWork(tx *transaction.Transaction, predOID base.OutputID, succSlot uint32, lib *ledger.Library) bool {
	predData := m.mineOutputData(predOID)
	if predData == nil {
		return false
	}
	predOut, err := ledger.OutputFromBytes(predData)
	if err != nil {
		return false
	}
	predLock, err := ledger.MineLockFromBytesWithLib(predOut.MustAt(int(ledger.ConstraintIndexLock)), lib)
	if err != nil {
		return false
	}
	predSlot := predOID.Slot()
	if succSlot < predSlot {
		return false
	}
	needK := lib.Constants.MineRequiredK(predLock.B, uint64(succSlot-predSlot))
	if tx.MineWorkIsTxID() {
		v, _ := tx.MineProofOfWork64()
		return uint64(bits.TrailingZeros64(v)) >= needK
	}
	sig, err := tx.Signature()
	if err != nil || sig.SignatureType != base.SignatureTypeED25519 {
		return false
	}
	unlock, err := tx.UnlockParameters(0, ledger.ConstraintIndexLock)
	if err != nil || len(unlock) != txbuildercore.MineUnlockParamsLen {
		return false
	}
	var nonce [txbuildercore.MineNonceLen]byte
	copy(nonce[:], unlock[txbuildercore.MineVRFProofLen:])
	beta, err := vrf.Verify(sig.MustPubicKeyED25519(), txbuildercore.MineVRFMessage(predOID, succSlot, nonce), unlock[:txbuildercore.MineVRFProofLen])
	if err != nil {
		return false
	}
	return uint64(trailingZeroBits(beta)) >= needK
}

// mineOutputData returns the raw bytes of a mine chain output, from the LRB
// state if it is the confirmed tip, otherwise from its transaction in the
// txstore.
func (m *Monitor) mineOutputData(oid base.OutputID) []byte {
	if rdr, err := m.env.LatestReliableState(); err == nil {
		if data, ok := rdr.GetUTXO(oid); ok {
			return data
		}
	}
	txid := oid.TransactionID()
	txBytes := m.env.TxBytesStore().GetTxBytes(&txid)
	if len(txBytes) == 0 {
		return nil
	}
	tx, err := transaction.Parse(txBytes)
	if err != nil {
		return nil
	}
	o, err := tx.ProducedOutputAt(oid.Index())
	if err != nil {
		return nil
	}
	return o.Bytes()
}

// minerOf returns the controller of the minted output: the one produced output
// that is not the mine chain successor itself.
func minerOf(tx *transaction.Transaction, chainOutputIndex byte) string {
	for i := 0; i < tx.NumProducedOutputs(); i++ {
		if byte(i) == chainOutputIndex {
			continue
		}
		o, err := tx.ProducedOutputAt(byte(i))
		if err != nil {
			continue
		}
		if iv := o.IndexValues(); len(iv) > 0 && len(iv[0]) > 0 {
			return hex.EncodeToString(iv[0])
		}
	}
	return ""
}

// trailingZeroBits counts trailing zero bits of the VRF output, which is the
// proof-of-work measure the mine constraint requires.
func trailingZeroBits(h []byte) int {
	n := 0
	for i := len(h) - 1; i >= 0; i-- {
		if h[i] == 0 {
			n += 8
			continue
		}
		return n + bits.TrailingZeros8(h[i])
	}
	return n
}

// contest summarizes the window, dropping observations older than it.
func (m *Monitor) contest(lrbSlot uint32) *mineContest {
	m.mutex.Lock()
	defer m.mutex.Unlock()

	keep := m.observed[:0]
	for _, o := range m.observed {
		if o.slot+contestWindowSlots >= lrbSlot {
			keep = append(keep, o)
		}
	}
	m.observed = keep
	if len(m.observed) == 0 {
		return nil
	}

	ret := &mineContest{WindowSlots: contestWindowSlots}
	miners := make(map[string]struct{})
	racing := make(map[base.OutputID]int)
	for _, o := range m.observed {
		if !o.verified {
			ret.Rejected++
			continue
		}
		ret.Submissions++
		if o.miner != "" {
			miners[o.miner] = struct{}{}
		}
		racing[o.predecessor]++
		if o.when.Unix() > ret.LastSeenUnix {
			ret.LastSeenUnix = o.when.Unix()
			ret.Difficulty = o.difficulty
		}
	}
	ret.CompetingMiners = len(miners)
	for _, n := range racing {
		if n > ret.MaxRacingSamePredecessor {
			ret.MaxRacingSamePredecessor = n
		}
	}
	return ret
}

// ------------------------------------------------- periodic + historical tiers

func (m *Monitor) collectLoop() {
	// first pass right away so the page has something beyond the live tier
	m.collectOnce()
	t := time.NewTicker(censusPeriod)
	defer t.Stop()
	for {
		select {
		case <-m.env.Ctx().Done():
			return
		case <-t.C:
			m.collectOnce()
		}
	}
}

func (m *Monitor) collectOnce() {
	err := util.CatchPanicOrError(func() error {
		census, err := m.collectCensus()
		if err != nil {
			return err
		}
		hist := m.collectMineHistory()
		part := m.collectParticipation()

		m.mutex.Lock()
		m.census = census
		if hist != nil {
			m.mineHis = hist
		}
		if part != nil {
			m.participation = part
		}
		m.mutex.Unlock()
		return nil
	})
	if err != nil {
		m.env.Log().Warnf("[monitor] collector: %v", err)
	}
}

// Account class names, keyed off the lock kind plus the chain constraint.
// Foundries and plain chains share classOtherChain; the mine chain's open
// mineLock is not a holder lock and lands in classOther with the stem.
const (
	classSequencer  = "sequencers"
	classDelegation = "delegations"
	classOtherChain = "other chains"
	classSigLock    = "siglocks"
	classOther      = "other locks"
)

// collectCensus walks the whole LRB state once. Everything it needs — amount,
// lock kind, index values, chain constraint — is carried by the output itself,
// so the controllers partition is never touched.
func (m *Monitor) collectCensus() (*censusSection, error) {
	start := time.Now()
	br := m.env.GetLatestReliableBranch()
	if br == nil {
		return nil, errNoLRB
	}
	// Keep the full scan off the cached reader used by the sequencer. The
	// selected LRB is committed, and its immutable root anchors this pass.
	// Disable the private reader's trie cache for this one-shot traversal.
	rdr, err := multistate.NewSugaredReadableState(m.env.StateStore(), br.Root, 0)
	if err != nil {
		return nil, err
	}
	lib := ledger.L(base.MaxSlot)

	ret := &censusSection{}
	classes := make(map[string]*classRow)
	// distinct controllers seen, for the address count. A set rather than an
	// aggregate: memory is bounded by the number of controllers, not by UTXOs.
	byController := make(map[string]struct{})
	idleTargets := make(map[base.ChainID]*idleTargetRow)

	classOf := func(o *ledger.Output, chained bool) string {
		switch o.Lock().Name() {
		case ledger.DelegateLockName:
			return classDelegation
		case ledger.SigLockName:
			if !chained {
				return classSigLock
			}
			// chained sigLock output: a sequencer, or any other chain
			if seqBytes, err := o.ConstraintAt(ledger.SequencerConstraintFixedIndex); err == nil && len(seqBytes) > 0 {
				if _, err := ledger.SequencerConstraintFromBytesWithLib(seqBytes, lib); err == nil {
					return classSequencer
				}
			}
			return classOtherChain
		default:
			return classOther
		}
	}

	// The pass walks the whole state, so it must not outlive a shutdown: the
	// context is polled per output, the same way snapshot writing does it.
	ctx := m.env.Ctx()
	interrupted := false

	err = rdr.IterateUTXOs(func(o ledger.OutputWithID) bool {
		select {
		case <-ctx.Done():
			interrupted = true
			return false
		default:
		}

		amount := o.Output.TokenBalance()
		ret.NumUTXOs++
		ret.TotalBalance += amount
		switch multistate.IdleClassOf(o, br.Slot()) {
		case multistate.IdleSigLock:
			ret.IdleSigLock += amount
		case multistate.IdleDelegation:
			ret.IdleDelegations += amount
			if lock, ok := o.Output.Lock().(*ledger.DelegateLock); ok {
				row := idleTargets[lock.Target]
				if row == nil {
					row = &idleTargetRow{Target: lock.Target.StringHex()}
					idleTargets[lock.Target] = row
				}
				row.NumDelegations++
				row.Balance += amount
			}
		case multistate.DelegationInWindow:
			ret.DelegationsInWindow += amount
		case multistate.DelegationAwaitingFreeze:
			ret.DelegationsAwaitingFreeze += amount
		}

		_, chained := o.ExtractChainID()
		cl := classOf(o.Output, chained)
		switch {
		case chained:
			ret.NumChained++
			ret.OnChainBalance += amount
		default:
			ret.NonChainedBalance += amount
			if cl == classSigLock {
				ret.NumSigLock++
			} else {
				ret.NumConditional++
			}
		}

		row := classes[cl]
		if row == nil {
			row = &classRow{Class: cl}
			classes[cl] = row
		}
		row.NumUTXOs++
		row.Balance += amount

		// Only classes that represent a holder count as an address: the stem, the
		// mine chain and other framework locks carry index values that are not
		// accounts.
		if cl == classOther {
			return true
		}
		// The controller is index-values entry 0. A delegation is indexed under
		// both master and target, so taking it by position rather than by every
		// index value is what keeps one holder from being counted twice.
		iv := o.Output.IndexValues()
		if len(iv) == 0 || len(iv[0]) == 0 {
			return true
		}
		byController[string(iv[0])] = struct{}{}
		return true
	})
	if err != nil {
		return nil, err
	}
	if interrupted {
		return nil, errInterrupted
	}

	ret.NumControllers = len(byController)
	ret.IdleCapital = ret.IdleSigLock + ret.IdleDelegations
	for _, row := range idleTargets {
		ret.IdleDelegationTargets = append(ret.IdleDelegationTargets, *row)
	}
	sort.Slice(ret.IdleDelegationTargets, func(i, j int) bool {
		return ret.IdleDelegationTargets[i].Balance > ret.IdleDelegationTargets[j].Balance
	})
	for _, row := range classes {
		if br.Supply > 0 {
			row.ShareOfSupply = float64(row.Balance) / float64(br.Supply)
		}
		ret.Classes = append(ret.Classes, *row)
	}
	sort.Slice(ret.Classes, func(i, j int) bool { return ret.Classes[i].Balance > ret.Classes[j].Balance })

	ret.AsOf = asOf{Slot: br.Slot(), Unix: time.Now().Unix(), DurationMs: time.Since(start).Milliseconds()}
	return ret, nil
}

// errInterrupted marks a census pass abandoned because the node is shutting
// down. The previous pass stays on display rather than being replaced by a
// partial one.
var errInterrupted = errors.New("census pass interrupted by shutdown")

// collectMineHistory walks the mine chain backwards through the txstore. Only
// the tip lives in the state, so pace and difficulty over time can be had no
// other way (short of streaming transits as they happen).
func (m *Monitor) collectMineHistory() *mineHistorySection {
	start := time.Now()
	br := m.env.GetLatestReliableBranch()
	if br == nil {
		return nil
	}
	rdr, err := m.env.LatestReliableState()
	if err != nil {
		return nil
	}
	tip, err := rdr.GetChainOutputWithChainID(base.MineChainID)
	if err != nil {
		return nil
	}
	lib := ledger.L(base.MaxSlot)
	store := m.env.TxBytesStore()

	// both windows are anchored on the LRB slot, not on the tip: if mining has
	// stalled, the last hour genuinely holds fewer transits
	windowSlots := uint32(mineCountWindow / ledger.SlotDuration())
	chartSlots := uint32(mineChartWindow / ledger.SlotDuration())
	cutoffBelow := func(span uint32) uint32 {
		if br.Slot() > span {
			return br.Slot() - span
		}
		return 0
	}
	cutoff, chartCutoff := cutoffBelow(windowSlots), cutoffBelow(chartSlots)
	ret := &mineHistorySection{
		Transits:         make([]mineTransit, 0, mineHistoryDepth),
		WindowSlots:      int(windowSlots),
		ChartWindowSlots: int(chartSlots),
	}
	miners := make(map[string]struct{})

	oid := tip.ID
	for steps := 0; ; steps++ {
		if steps == mineHistoryMaxSteps {
			ret.TruncatedBy = "step cap reached; the count is a lower bound"
			break
		}
		txid := oid.TransactionID()
		txBytes := store.GetTxBytes(&txid)
		if len(txBytes) == 0 {
			ret.TruncatedBy = "txstore does not reach further back"
			break
		}
		tx, err := transaction.Parse(txBytes)
		if err != nil {
			ret.TruncatedBy = "unparseable transaction in the txstore"
			break
		}
		o, err := tx.ProducedOutputAt(oid.Index())
		if err != nil {
			ret.TruncatedBy = "mine output missing from its transaction"
			break
		}
		// the genesis mine output is the chain origin, not a mined transit: it
		// belongs neither in the list nor in the count
		cc := o.ChainConstraint()
		if cc == nil || cc.IsOrigin() {
			ret.TruncatedBy = "reached the genesis mine output"
			break
		}
		inChart := oid.Slot() >= chartCutoff
		if oid.Slot() >= cutoff {
			ret.MinedLastHour++
		} else if !inChart && len(ret.Transits) >= mineHistoryDepth {
			// past both windows and the reported list is full: nothing left to learn
			break
		}
		tr := mineTransit{Slot: oid.Slot()}
		if lockBytes, err := o.ConstraintAt(ledger.ConstraintIndexLock); err == nil {
			if ml, err := ledger.MineLockFromBytesWithLib(lockBytes, lib); err == nil {
				tr.Difficulty = ml.B
			}
		}
		// the reward is the payout output, which mineLock pins at index 1 and
		// sig-locks to the transaction signer: its holder ID is the miner
		payout, err := tx.ProducedOutputAt(minePayoutOutputIndex)
		if err != nil {
			ret.TruncatedBy = "payout output missing from a mine transaction"
			break
		}
		if iv := payout.IndexValues(); len(iv) > 0 {
			tr.Miner = hex.EncodeToString(iv[0])
		}
		if len(ret.Transits) < mineHistoryDepth {
			ret.Transits = append(ret.Transits, tr)
		}
		if inChart {
			// the payout output is sig-locked to the miner: its amount is the reward
			// actually collected
			ret.Series = append(ret.Series, mineSample{Slot: tr.Slot, Difficulty: tr.Difficulty})
			ret.ChartTransits++
			ret.PaidOut += payout.TokenBalance()
			miners[tr.Miner] = struct{}{}
		}

		// step back to the predecessor mine output
		prev, err := tx.InputAt(cc.PredecessorInputIndex)
		if err != nil {
			ret.TruncatedBy = "predecessor input missing"
			break
		}
		oid = prev
	}

	ret.Depth = len(ret.Transits)
	ret.NumMiners = len(miners)
	// pace: slot gaps between consecutive transits (the list is newest first)
	var sum, n int
	for i := 0; i+1 < len(ret.Transits); i++ {
		gap := int(ret.Transits[i].Slot) - int(ret.Transits[i+1].Slot)
		ret.Transits[i].Pace = gap
		sum += gap
		n++
	}
	ret.PaceWindow = n
	if n > 0 {
		ret.MeanPace = float64(sum) / float64(n)
	}
	ret.AsOf = asOf{Slot: br.Slot(), Unix: time.Now().Unix(), DurationMs: time.Since(start).Milliseconds()}
	return ret
}

// seqParticipation is the result of one participation back-walk: per sequencer,
// how many of the windowSlots slots before the LRB carry none of its settled
// milestones.
type seqParticipation struct {
	windowSlots int
	missed      map[base.ChainID]int
}

// collectParticipation walks every sequencer chain backwards through the txstore,
// over the participationSlots slots before the LRB slot, and counts the slots
// none of its milestones settled in. Every milestone of a sequencer settled in
// the LRB is an ancestor of its chain output in the LRB state, so the walk sees
// exactly those. The LRB slot itself is left out: it holds the branch alone.
// A chain younger than the window counts as missing the slots before its
// origin. A chain the txstore does not reach back far enough for is left out.
func (m *Monitor) collectParticipation() *seqParticipation {
	br := m.env.GetLatestReliableBranch()
	if br == nil || br.Slot() <= participationSlots {
		return nil
	}
	rdr, err := m.env.LatestReliableState()
	if err != nil {
		return nil
	}
	lib := ledger.L(base.MaxSlot)
	from := br.Slot() - participationSlots
	var tips []base.OutputID
	ids := make(map[base.OutputID]base.ChainID)
	err = rdr.IterateChainedOutputs(func(o ledger.OutputWithChainID) bool {
		if o.ID.Slot() < from {
			return true
		}
		if seqBytes, err := o.Output.ConstraintAt(ledger.SequencerConstraintFixedIndex); err == nil && len(seqBytes) > 0 {
			if _, err = ledger.SequencerConstraintFromBytesWithLib(seqBytes, lib); err == nil {
				tips = append(tips, o.ID)
				ids[o.ID] = o.ChainID
			}
		}
		return true
	})
	if err != nil {
		return nil
	}
	ret := &seqParticipation{windowSlots: participationSlots, missed: make(map[base.ChainID]int)}
	store := m.env.TxBytesStore()
	for _, tip := range tips {
		if m.env.Ctx().Err() != nil {
			return nil
		}
		if n, complete := participatedSlots(store, tip, from, br.Slot()); complete {
			ret.missed[ids[tip]] = participationSlots - n
		}
	}
	return ret
}

// participatedSlots walks a chain back from its output tip and counts the slots
// in [from, to) that hold one of its outputs. complete is false when the walk
// ran out of txstore or of steps before leaving the window or reaching the origin.
func participatedSlots(store global.TxBytesStore, tip base.OutputID, from, to uint32) (n int, complete bool) {
	slots := make(map[uint32]struct{})
	oid := tip
	for steps := 0; steps < participationMaxSteps; steps++ {
		if oid.Slot() < from {
			return len(slots), true
		}
		if oid.Slot() < to {
			slots[oid.Slot()] = struct{}{}
		}
		txid := oid.TransactionID()
		txBytes := store.GetTxBytes(&txid)
		if len(txBytes) == 0 {
			break
		}
		tx, err := transaction.Parse(txBytes)
		if err != nil {
			break
		}
		o, err := tx.ProducedOutputAt(oid.Index())
		if err != nil {
			break
		}
		cc := o.ChainConstraint()
		if cc == nil {
			break
		}
		if cc.IsOrigin() {
			return len(slots), true
		}
		if oid, err = tx.InputAt(cc.PredecessorInputIndex); err != nil {
			break
		}
	}
	return len(slots), false
}

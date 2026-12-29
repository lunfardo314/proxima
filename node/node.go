package node

import (
	"bytes"
	"fmt"
	"net/http"
	"runtime"
	"runtime/debug"
	"slices"
	"sync"
	"time"

	"github.com/lunfardo314/easyfl/slicepool"
	"github.com/lunfardo314/proxima/core/core_modules/snapshot_restore"
	"github.com/lunfardo314/proxima/core/core_modules/txlogger"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/core/workflow"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/freezeburn"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/peering"
	"github.com/lunfardo314/proxima/sequencer"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/diskusage"
	"github.com/lunfardo314/unitrie/adaptors/badger_adaptor"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"github.com/spf13/viper"
)

type (
	ProximaNode struct {
		*global.Global
		multiStateDB              *badger_adaptor.DB
		txBytesStore              global.TxBytesStore
		txLogger                  *txlogger.TxLoggerModule
		txLogOnOffAPI             bool
		peers                     *peering.Peers
		sequencer                 sequencer.Sequencer
		workflow                  *workflow.Workflow
		workProcessesStopStepChan chan struct{}
		dbClosedWG                sync.WaitGroup
		started                   time.Time
		// apiMux is the private ServeMux shared by the API server and the
		// streaming endpoints (created in startAPIServer). Kept off
		// http.DefaultServeMux so the API port never serves anything registered
		// on the default mux by an unrelated import (e.g. net/http/pprof).
		apiMux *http.ServeMux
		metrics
	}

	metrics struct {
		lrbSlotsBehind        prometheus.Gauge
		lrbCoverage           prometheus.Gauge
		lrbSupply             prometheus.Gauge
		lrbNumSeq             prometheus.Gauge
		pastConeSize          prometheus.Gauge
		numTxDependencies     prometheus.Gauge
		counterTxDependencies prometheus.Counter
		diskSpace             prometheus.Gauge
		validationTimeNs      prometheus.Gauge
		validationNumUTXO     prometheus.Gauge
		branchInflationBonus  prometheus.Gauge
		branchMutations       prometheus.Counter
		branchCounter         prometheus.Counter
		txValidatedTotal      prometheus.Counter
		txConfirmedTotal      prometheus.Counter
		// LRB-scoped inflation split. Note the difference from branchInflationBonus
		// above: that one is the last branch attached on this node, any lineage.
		lrbChainInflationTotal       prometheus.Counter
		lrbSupplyAlerts              prometheus.Counter
		lrbFrozenAlerts              prometheus.Counter
		lrbBranchInflationBonusTotal prometheus.Counter
		lrbParentNotHeaviest         prometheus.Counter
		mineRemaining                prometheus.Gauge
		mineAmountTotal              prometheus.Counter
		mineDifficulty               prometheus.Gauge
	}

	// lrbObservation is the previous LRB sample the inflation and mining counters
	// derive their increments from. Supply and the mine chain's R are absolute
	// values on the branch, so the increments are exact even when a poll skips a
	// slot. The first sample only seeds the state, so a node restart never injects
	// a history-sized jump into the counters.
	lrbObservation struct {
		seeded    bool
		slot      uint32
		supply    uint64
		mineR     uint64
		haveMineR bool
		// the LRB slot of the last frozen-coverage check
		frozenCheckSlot uint32
		// the last sequencer the frozen-coverage check reached; the next check starts after it
		frozenCursor base.ChainID
	}
)

func New() *ProximaNode {
	viper.SetConfigName("proxima")
	viper.SetConfigType("yaml")
	viper.AddConfigPath(".")
	err := viper.ReadInConfig()
	util.AssertNoError(err)
	ret := &ProximaNode{
		Global:                    global.NewFromConfig(),
		workProcessesStopStepChan: make(chan struct{}),
		started:                   time.Now(),
	}
	ret.registerMetrics()
	return ret
}

const waitAllProcessesStopTimeout = 20 * time.Second

// WaitAllWorkProcessesStopped wait everything to stop before closing databases
func (p *ProximaNode) WaitAllWorkProcessesStopped() {
	<-p.Ctx().Done()
	p.workProcessesStopStepChan <- struct{}{} // first step release DB close goroutines
	p.Log().Infof("waiting all processes to stop for up to %v", waitAllProcessesStopTimeout)
	p.Global.WaitAllWorkProcessesStop(waitAllProcessesStopTimeout)
	close(p.workProcessesStopStepChan) // second step signals to release DB close goroutines
}

// WaitAllDBClosed ensuring databases have been closed
func (p *ProximaNode) WaitAllDBClosed() {
	p.dbClosedWG.Wait()
}

func (p *ProximaNode) StateStore() global.Store {
	return p.multiStateDB
}

func (p *ProximaNode) TxBytesStore() global.TxBytesStore {
	return p.txBytesStore
}

// GetTxBytes reads through the txstore writer's cache, so a transaction just
// attached is found before the writer has flushed it to the store.
func (p *ProximaNode) GetTxBytes(txid *base.TransactionID) []byte {
	return p.workflow.GetTxBytes(txid)
}

func (p *ProximaNode) GetOracleData(branch base.TransactionID) []byte {
	return p.workflow.GetOracleData(branch)
}

// PullFromPeers broadcasts a pull, except that a transaction older than the purged txstores keep
// is asked of the trusted dagstores, the only ones that still hold it, while one is alive.
func (p *ProximaNode) PullFromPeers(txid base.TransactionID) int {
	if p.workflow != nil && p.workflow.IsPurgedTxID(txid) {
		if n := p.peers.PullTransactionFromDAGStores(txid); n > 0 {
			return n
		}
	}
	return p.peers.PullTransactionsFromPeers(txid)
}

func (p *ProximaNode) GetOwnSequencerID() *base.ChainID {
	if p.sequencer == nil {
		return nil
	}
	return util.Ref(p.sequencer.SequencerID())
}

// ConsensusContribution overrides the default (0) from the embedded *global.Global:
// reports the running sequencer's own consensus mass (0 if no sequencer). Consumed by
// the peering connectivity overlay (see peering/network_connectivity.md).
func (p *ProximaNode) ConsensusContribution() uint64 {
	if p.sequencer == nil {
		return 0
	}
	return p.sequencer.ConsensusContribution()
}

func (p *ProximaNode) readInTraceTags() {
	p.Global.StartTracingTags(viper.GetStringSlice("trace_tags")...)
}

// readInHealthRelief installs the health-relief window (see global.SetHealthRelief) and refuses
// to start on the boolean key it replaces. Relief is a convention the whole network takes
// together, so a node which silently started with a different rule than its peers — either by
// carrying a key nobody reads any more, or by reverting to full enforcement — is exactly the
// failure the window is meant to avoid.
func (p *ProximaNode) readInHealthRelief() {
	if viper.IsSet("suppress_health_enforcement") {
		p.Log().Fatalf("config key 'suppress_health_enforcement' is no longer supported. Use the 'health_relief' section " +
			"(from_slot, to_slot, numerator, denominator), with the same values on every node")
	}
	if !viper.IsSet("health_relief") {
		return
	}
	fromSlot := viper.GetInt64("health_relief.from_slot")
	toSlot := viper.GetInt64("health_relief.to_slot")
	fraction := global.Fraction{
		Numerator:   viper.GetInt("health_relief.numerator"),
		Denominator: viper.GetInt("health_relief.denominator"),
	}
	if err := global.SetHealthRelief(fromSlot, toSlot, fraction); err != nil {
		p.Log().Fatalf("%v", err)
	}
	// The ledger's own fraction is not logged: the ledger is not initialised yet.
	p.Log().Warnf("HEALTH RELIEF configured: slots [%d, %d], healthy-branch fraction %s. "+
		"Every node on the network must run the same window and the same fraction",
		fromSlot, toSlot, fraction.String())
}

// Start starts the node
func (p *ProximaNode) Start() {
	p.Log().Infof(global.BannerString())
	p.readInTraceTags()
	p.readInHealthRelief()
	p.startOpenFilesWatch() // before the databases are opened: they start compacting at once
	p.startDiskSpaceWatch()

	var initStep string

	if viper.GetBool("disable_slicepool") {
		slicepool.Disable() // disables optimized memory allocation in EasyFL and just uses standard make({}byte, size)
		p.Log().Infof("DISABLE optimized memory allocation in EasyFL")
	} else {
		p.Log().Infof("optimized memory allocation in EasyFL ENABLED")
	}

	err := util.CatchPanicOrError(func() error {
		initStep = "startMetrics"
		p.startMetrics()
		initStep = "checkAndRestoreOnStartup"
		if restored, err := snapshot_restore.CheckAndRestoreOnStartup(p); err != nil {
			return fmt.Errorf("state cleanup restore failed: %w", err)
		} else if restored {
			p.Log().Infof("state restored from snapshot, continuing with normal startup")
		}
		initStep = "initMultiStateLedger"
		p.initMultiStateLedger()
		initStep = "initTxStore"
		p.initTxStore()
		initStep = "initTxLogger"
		p.initTxLogger()
		initStep = "initPeering"
		p.initPeering()

		initStep = "startWorkflow"
		p.startWorkflow()
		initStep = "startSequencer"
		p.startSequencer()
		initStep = "startAPIServer"
		p.startAPIServer()
		p.startStreaming()
		initStep = "startPProfIfEnabled"
		p.startPProfIfEnabled()
		initStep = "startMemDAGDebugAPIIfEnabled"
		p.startMemDAGDebugAPIIfEnabled()
		return nil
	}, true)
	if err != nil {
		p.Log().Fatalf("error during startup step '%s': %v%s", initStep, err, openFilesHint(err))
	}
	p.Log().Infof("Proxima node has been started successfully")
	p.Log().Debug("running in debug mode")

	p.initMemoryLimit()
	p.goLoggingMemStats()
	p.goLoggingSync()
}

func (p *ProximaNode) initPeering() {
	var err error
	p.peers, err = peering.NewPeersFromConfig(p)
	util.AssertNoError(err)

	p.peers.Run()

	go func() {
		<-p.Ctx().Done()
		p.peers.Stop()
	}()
}

func (p *ProximaNode) startWorkflow() {
	p.workflow = workflow.StartFromConfig(p, p.peers)
}

func (p *ProximaNode) startSequencer() {
	// Bootstrap-from-old-state (sync_semantics.md §5.2 scenario 7): the startup decision
	// determined the whole network is stalled at an old state with no fresher snapshot to
	// adopt. The node will never become "synced", so force the sequencer to start (else it
	// would wait forever) so it can issue the bootstrap transactions that advance the network.
	var extraOpts []sequencer.ConfigOption
	if snapshot_restore.BootstrapFromOldState.Load() {
		p.Log().Warnf("bootstrap-from-old-state: forcing the sequencer to start without waiting for sync")
		extraOpts = append(extraOpts, sequencer.WithDoNotWaitForSync)
	}
	seq, err := sequencer.NewFromConfig(p.workflow, extraOpts...)
	if err != nil {
		p.Log().Errorf("can't start sequencer: '%v'", err)
		return
	}
	if seq == nil {
		p.Log().Infof("sequencer is not configured or disabled")
		return
	}
	p.sequencer = seq
	version, configured := sequencer.VersionFromConfig()
	if configured != "" && configured != version {
		p.Log().Warnf("sequencer version '%s' is not available (compiled in: %v), starting '%s'", configured, sequencer.Versions(), version)
	}
	p.Log().Infof("starting sequencer version '%s'", version)
	if viper.IsSet("sequencer.max_frozen_delegations") {
		p.Log().Warnf("node config key 'sequencer.max_frozen_delegations' is deprecated and ignored: the per-epoch freeze cap is " +
			"'max_frozen_delegations' in the sequencer data, set with 'proxi node seq set-params --max_frozen_delegations'")
	}
	p.sequencer.Start()
}

const defaultMetricsPort = 14000

func (p *ProximaNode) startMetrics() {
	if !viper.GetBool("metrics.enable") {
		p.Log().Infof("Prometheus metrics disabled")
		return
	}
	port := viper.GetInt("metrics.port")
	if port == 0 {
		p.Log().Warnf("metrics.port not specified. Will use %d for Prometheus metrics exposure", defaultMetricsPort)
		port = defaultMetricsPort
	}
	reg := p.MetricsRegistry()
	reg.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		collectors.NewBuildInfoCollector(),
	)
	// Serve metrics on a private mux, not http.DefaultServeMux, so the metrics
	// port exposes only /metrics — never the API/streaming/pprof handlers other
	// components register on the default mux.
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.HandlerFor(
		reg,
		promhttp.HandlerOpts{
			Registry: reg,
		},
	))
	// Timeouts as on the API server, so slow or idle clients cannot hold connections open.
	srv := &http.Server{
		Addr:              fmt.Sprintf(":%d", port),
		Handler:           mux,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       10 * time.Second,
		WriteTimeout:      10 * time.Second,
		IdleTimeout:       10 * time.Second,
	}
	go func() {
		p.Log().Fatal(srv.ListenAndServe())
	}()
	p.Log().Infof("Prometheus metrics exposed on port %d", port)
}

// defaultGOGC is the default GOGC value when memory.limit_mb is configured.
// Lower than Go's default (100) to keep the heap compact and prevent GC stall
// during allocation bursts. With GOGC=50, GC triggers when heap grows to 1.5x
// live data (vs 2x at default 100), running ~2x more often.
const defaultGOGC = 50

func (p *ProximaNode) initMemoryLimit() {
	limitBytes := p.MemLimitBytes()
	if limitBytes == 0 {
		return
	}
	limitMB := limitBytes >> 20
	debug.SetMemoryLimit(int64(limitBytes))
	p.Log().Infof("[memory] soft GC limit set to %d MB", limitMB)

	// set GOGC: configurable via memory.gogc, default 50
	gogc := viper.GetInt("memory.gogc")
	if gogc <= 0 {
		gogc = defaultGOGC
	}
	oldGOGC := debug.SetGCPercent(gogc)
	p.Log().Infof("[memory] GOGC set to %d (was %d)", gogc, oldGOGC)

	// memory watchdog: graceful shutdown when stress reaches 100% (allocated >= limit)
	p.RepeatInBackground("memory_watchdog", 5*time.Second, func() bool {
		stress := p.MemoryStressLevel()
		if stress >= 100 {
			p.GracefulShutdown(fmt.Sprintf("memory stress %d%% (allocated >= limit %d MB)", stress, limitMB))
			return false
		}
		if stress >= 80 {
			p.Log().Warnf("[memory] stress %d%% approaching limit %d MB", stress, limitMB)
		}
		return true
	})
}

func (p *ProximaNode) goLoggingMemStats() {
	const memStatsLogPeriodDefault = 10 * time.Second

	var memStats runtime.MemStats

	p.RepeatInBackground("logging_memStats", memStatsLogPeriodDefault, func() bool {
		runtime.ReadMemStats(&memStats)
		_, availableHDD, _ := diskusage.GetDiskUsage("/")
		availableMB := float64(availableHDD) / (1 << 20)
		p.diskSpace.Set(availableMB)

		availableGB := float64(availableHDD) / (1 << 30)
		diskSpace := ""
		if availableGB > 0 {
			diskSpace = fmt.Sprintf(", available disk space: %.2f GB", availableGB)
		}
		pipelineStr := ""
		if p.workflow != nil {
			pipelineStr = fmt.Sprintf(", pipeline: %d", p.workflow.PipelineSize())
		}
		p.Log().Infof("[memstats] current slot: %d, [%s]%s, uptime: %v, allocated memory: %.1f MB, GC counter: %d, Goroutines: %d%s",
			ledger.TimeNow().Slot,
			p.CounterLines().Join(","),
			pipelineStr,
			time.Since(p.started).Round(time.Second),
			float32(memStats.Alloc*10/(1<<20))/10,
			memStats.NumGC,
			runtime.NumGoroutine(),
			diskSpace,
		)

		if availableGB > 0 && availableGB < 2 {
			p.Log().Warnf("------- available disk space is < 2 GB !!! ----------")
		}
		return true
	})
}

func (p *ProximaNode) goLoggingSync() {
	const (
		syncLogPeriodDefault = 10 * time.Second
		slotSyncThreshold    = 5
	)

	// The LRB-derived counters (confirmed transactions, inflation, mining) are
	// bumped from updateLRBMetrics on each observed advance of the LRB slot. Their
	// per-branch inputs — lrb.NumConfirmedTransactions in particular — are slot
	// deltas, not cumulative totals. During forking/lineage switches the LRB slot
	// can stand still or wobble; the counters are approximate over those windows
	// but they're rare in steady state.
	var prevLRB lrbObservation

	p.RepeatInBackground("logging_sync", syncLogPeriodDefault, func() bool {
		start := time.Now()
		lrb := p.GetLatestReliableBranch()
		if lrb == nil {
			p.Log().Warnf("[sync] can't find latest reliable branch")
			return true
		}
		curSlot := ledger.TimeNow().Slot
		lrbSlot := lrb.Stem.ID.Slot()
		slotsBehind := curSlot - lrbSlot
		p.lrbSlotsBehind.Set(float64(slotsBehind))
		cov := p.workflow.Branches().LedgerCoverage(lrb.TxID())
		msg := fmt.Sprintf("[sync] latest reliable branch is %d slots behind from now, current slot: %d, coverage: %s (%v)",
			slotsBehind, curSlot, util.Th(cov), time.Since(start))
		if slotsBehind <= slotSyncThreshold {
			p.Log().Info(msg)
		} else {
			p.Log().Warn(msg)
		}

		p.lrbCoverage.Set(float64(cov))
		p.lrbSupply.Set(float64(lrb.Supply))
		p.lrbNumSeq.Set(float64(lrb.NumSeq))

		p.updateLRBMetrics(lrb, &prevLRB)
		return true
	})
}

// updateLRBMetrics accounts everything the counters take from an LRB advance:
// confirmed transactions, and the split of the supply growth into mined amount,
// branch inflation bonus and chain inflation. It also exposes the fair-launch
// mine chain state of the LRB.
//
// The mined amount and the supply growth are exact: both are read as absolute
// values off the branch. The branch inflation bonus is per-branch data, so only
// the bonus of the sampled branch is counted; if the poll misses a slot, that
// slot's bonus lands on chain inflation instead. The three components add up to
// the supply growth, except across a lineage switch, where the growth can come
// out smaller than the components and chain inflation is then reported as zero.
func (p *ProximaNode) updateLRBMetrics(lrb *multistate.BranchData, prev *lrbObservation) {
	slot := lrb.Stem.ID.Slot()
	if prev.seeded && slot <= prev.slot {
		return
	}
	mineR, mineB, haveMine := p.mineChainState(lrb)
	if haveMine {
		p.mineRemaining.Set(float64(mineR))
		p.mineDifficulty.Set(float64(mineB))
	}
	if !prev.seeded {
		*prev = lrbObservation{seeded: true, slot: slot, supply: lrb.Supply, mineR: mineR, haveMineR: haveMine}
		return
	}

	// the burn of library upgrade 8 lowers the supply once; it is not negative inflation
	var supplyDelta uint64
	if burned := freezeburn.BurnedAt(prev.slot, slot); lrb.Supply+burned > prev.supply {
		supplyDelta = lrb.Supply + burned - prev.supply
	}
	var minedDelta uint64
	if haveMine && prev.haveMineR && prev.mineR > mineR {
		minedDelta = prev.mineR - mineR
	}
	// on a branch the sequencer output carries exactly the branch inflation bonus:
	// branches get no chain inflation
	bonus := lrb.SequencerOutput.Output.Inflation()

	p.checkParentsHeaviest(lrb, prev.slot)
	p.txConfirmedTotal.Add(float64(lrb.NumConfirmedTransactions))
	p.mineAmountTotal.Add(float64(minedDelta))
	p.lrbBranchInflationBonusTotal.Add(float64(bonus))
	if accounted := minedDelta + bonus; accounted < supplyDelta {
		p.lrbChainInflationTotal.Add(float64(supplyDelta - accounted))
	}
	if allowed := supplyGrowthAllowance(prev.supply, prev.slot, slot); supplyDelta > allowed {
		p.lrbSupplyAlerts.Inc()
		p.Log().Warnf("[SUPPLY ALERT] supply grew by %s PROX from slot %d to %d, more than issuance allows (%s PROX): mined %s, branch bonus %s, chain inflation %s",
			util.Th(supplyDelta/base.PROX), prev.slot, slot, util.Th(allowed/base.PROX),
			util.Th(minedDelta/base.PROX), util.Th(bonus/base.PROX), util.Th((supplyDelta-min(supplyDelta, minedDelta+bonus))/base.PROX))
	}
	frozenCheckSlot, frozenCursor := prev.frozenCheckSlot, prev.frozenCursor
	if slot >= frozenCheckSlot+frozenCheckEverySlots {
		frozenCursor = p.checkFrozenCoverage(lrb, frozenCursor)
		frozenCheckSlot = slot
	}
	*prev = lrbObservation{seeded: true, slot: slot, supply: lrb.Supply, mineR: mineR, haveMineR: haveMine,
		frozenCheckSlot: frozenCheckSlot, frozenCursor: frozenCursor}
}

// checkParentsHeaviest counts and logs the branches of the LRB lineage, newer than sinceSlot, whose
// parent is not the branch with the most classical coverage of its slot: sequencers built on a
// lighter sibling, as they do when the heavier one's extra content is not shared
// (kb/dag_semantics.md, shared part of a branch's delta).
func (p *ProximaNode) checkParentsHeaviest(lrb *multistate.BranchData, sinceSlot uint32) {
	const maxSteps = 10
	br := lrb
	for step := 0; step < maxSteps && br.Stem.ID.Slot() > sinceSlot; step++ {
		parentID, ok := br.PredecessorBranchID()
		if !ok {
			return
		}
		parent := p.workflow.Branches().Get(parentID)
		if parent == nil {
			return
		}
		heaviest := parent
		for _, bd := range p.workflow.Branches().BranchDataForSlot(parentID.Slot()) {
			if bd.TotalCoverage > heaviest.TotalCoverage {
				heaviest = bd
			}
		}
		if heaviest != parent {
			brID, heaviestID := br.TxID(), heaviest.TxID()
			p.lrbParentNotHeaviest.Inc()
			p.Log().Infof("[shared score] branch %s built on %s (coverage %s, score %s), not on the heavier %s (coverage %s, lead %s, score %s)",
				brID.StringShort(), parentID.StringShort(), util.Th(parent.TotalCoverage), p.scoreString(parentID),
				heaviestID.StringShort(), util.Th(heaviest.TotalCoverage), util.Th(heaviest.TotalCoverage-parent.TotalCoverage),
				p.scoreString(heaviestID))
		}
		br = parent
	}
}

// scoreString is the score of a branch held in the memDAG, "n/a" otherwise.
func (p *ProximaNode) scoreString(branchID base.TransactionID) string {
	if vid := p.workflow.GetVertex(branchID); vid != nil {
		if score := vid.GetScoreP(); score != nil {
			return util.Th(*score)
		}
	}
	return "n/a"
}

const (
	// about a minute apart is enough for an alarm
	frozenCheckEverySlots = 6
	frozenAlertTolerance  = 1_000 * base.PROX
	// the index entries one check reads at most, so that its cost does not grow with the number of
	// chains or delegations: sequencers beyond the budget are checked by the next runs
	frozenCheckBudget = 20_000
	// the index entries read for one sequencer at most: anyone can plant entries under a sequencer's
	// chain ID, and a sequencer above the cap is skipped, with a log line, instead of read in full
	frozenCheckSequencerCap = 20_000
)

// checkFrozenCoverage compares, in the LRB state, the frozen coverage each active sequencer output
// carries in the current epoch with the balances of the delegations frozen to it now, read through
// the delegations' index under their target. Honest ledgers keep the two equal; frozen coverage
// above the delegations behind it, by more than the tolerance, is forged and is reported as a
// [FROZEN ALERT] warning with the counter. Only the sequencers with a latest milestone in the
// tippool are checked: an inactive one's frozen coverage counts nowhere until it moves, and a node
// add-on may go by its own view. Sequencers are taken in chain ID order from the one after cursor,
// round robin, until the budget of index entries is spent; the last one reached is returned as the
// next cursor.
func (p *ProximaNode) checkFrozenCoverage(lrb *multistate.BranchData, cursor base.ChainID) base.ChainID {
	var ids []base.ChainID
	for _, vid := range p.workflow.LatestMilestonesDescending() {
		if id := vid.SequencerID.Load(); id != nil {
			ids = append(ids, *id)
		}
	}
	if len(ids) == 0 {
		return cursor
	}
	// a private reader: the cached reader of the branch is shared with ingress, and its lock would be
	// held for every iteration
	rdr, err := multistate.NewSugaredReadableState(p.StateStore(), lrb.Root, 0)
	if err != nil {
		return cursor
	}
	slices.SortFunc(ids, func(a, b base.ChainID) int { return bytes.Compare(a[:], b[:]) })
	ids = slices.Compact(ids)
	first := slices.IndexFunc(ids, func(id base.ChainID) bool { return bytes.Compare(id[:], cursor[:]) > 0 })
	if first < 0 {
		first = 0
	}
	slot := lrb.Stem.ID.Slot()
	ts := base.T(slot, 0)
	entries := 0
	for n := 0; n < len(ids) && entries < frozenCheckBudget; n++ {
		id := ids[(first+n)%len(ids)]
		cursor = id
		var delegated int64
		read := 0
		err := rdr.IterateUTXOsForController(ledger.ControllerID(id[:]), func(oid base.OutputID, odata []byte) bool {
			entries++
			if read++; read > frozenCheckSequencerCap {
				return false
			}
			// the index holds whatever names the sequencer: only delegations to it count
			if o, err := ledger.OutputFromBytes(odata); err == nil {
				if d, isDelegation := ledger.AsDelegationOutput(o, oid); isDelegation && d.Target == id && d.IsInFrozenSlot(slot) {
					delegated += int64(o.TokenBalance())
				}
			}
			return true
		})
		if err != nil {
			return cursor
		}
		if read > frozenCheckSequencerCap {
			p.Log().Warnf("[frozen check] sequencer %s skipped at LRB slot %d: more than %d entries in its index", id.StringShort(), slot, frozenCheckSequencerCap)
			continue
		}
		seq, err := rdr.GetChainOutputWithID(id)
		if err != nil || !seq.Output.IsSequencerOutput() {
			continue
		}
		seqChain, isChain := ledger.AsOutputWithChainID(seq.Output, seq.ID)
		if !isChain {
			continue
		}
		frozen := seqChain.AdjustedFrozenCoverage(ts)
		if gap := frozen - delegated; gap > int64(frozenAlertTolerance) {
			p.lrbFrozenAlerts.Inc()
			p.Log().Warnf("[FROZEN ALERT] at LRB slot %d sequencer %s carries %s PROX of frozen coverage more than is frozen to it: frozen coverage %s PROX, frozen delegations %s PROX",
				slot, id.StringShort(), util.Th(gap/int64(base.PROX)), util.Th(frozen/int64(base.PROX)), util.Th(delegated/int64(base.PROX)))
		}
	}
	return cursor
}

// supplyGrowthAllowance is a generous ceiling on the supply growth between two LRB samples,
// computed in Go from the ledger constants: per slot, chain inflation on at most twice the
// supply (balances plus frozen coverage) at the slot-0 rate, one mining reward and one maximal
// branch bonus; doubled for transitions a branch includes late, plus 10,000 PROX. Honest growth
// stays far below it; a fabricated mint does not.
func supplyGrowthAllowance(supply uint64, fromSlot, toSlot uint32) uint64 {
	lib := ledger.L(toSlot)
	slots := uint64(toSlot - fromSlot)
	perSlot := 2*(supply/lib.MinimumInflatableAmount0) + lib.MineAmountAtSlot(toSlot) + lib.BranchInflationBonusBase(toSlot)
	return 2*slots*perSlot + 10_000*base.PROX
}

// mineChainState reads the remaining mintable amount R and the difficulty B from
// the mine chain output in the given branch's state. Returns false if the ledger
// has no mine chain (it may be exhausted or never have existed).
func (p *ProximaNode) mineChainState(lrb *multistate.BranchData) (r, b uint64, ok bool) {
	rdr, err := multistate.NewSugaredReadableState(p.StateStore(), lrb.Root, 0)
	if err != nil {
		return
	}
	o, err := rdr.GetChainOutputWithID(base.MineChainID)
	if err != nil {
		return
	}
	lockBin, err := o.Output.At(int(ledger.ConstraintIndexLock))
	if err != nil {
		return
	}
	mineLock, err := ledger.MineLockFromBytesWithLib(lockBin, ledger.L(o.ID.Slot()))
	if err != nil {
		return
	}
	return mineLock.R, mineLock.B, true
}

func (p *ProximaNode) registerMetrics() {
	p.lrbCoverage = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_lrb_coverage",
		Help: "ledger coverage of the latest reliable branch (LRB)",
	})
	p.lrbSlotsBehind = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_lrb_slots_behind",
		Help: "latest reliable branch (LRB) slots behind the current slot",
	})
	p.lrbNumSeq = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_lrb_num_seq",
		Help: "number of distinct sequencers in the past cone of the latest reliable branch. Consolidation quality: the whole network is the maximum, one is a branch which folded in nobody",
	})
	p.lrbSupply = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_lrb_supply",
		Help: "total supply on the latest reliable branch (LRB)",
	})
	p.pastConeSize = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_past_cone_size",
		Help: "number of transactions in the past cone delta of the sequencer transaction",
	})
	p.numTxDependencies = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_num_tx_dependencies",
		Help: "number of inputs plus endorsements in the transaction",
	})
	p.counterTxDependencies = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_counter_tx_dependencies",
		Help: "cumulative number of inputs plus endorsements in the transaction",
	})
	p.diskSpace = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_disk_space",
		Help: "available disk space in MB",
	})
	p.validationTimeNs = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_tx_validation_time_ns",
		Help: "transaction validation time in nanoseconds",
	})
	p.validationNumUTXO = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_tx_validation_num_utxo",
		Help: "total number of inputs and outputs in the transaction",
	})
	p.branchInflationBonus = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_branch_inflation_bonus",
		Help: "branch inflation bonus values of attached branches",
	})
	p.branchMutations = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_branch_mutations",
		Help: "cumulative number of mutation commands in branch commits",
	})
	p.branchCounter = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_branch_counter",
		Help: "cumulative number of branch commits on this node (one increment per committed branch, competing branches included)",
	})
	p.txValidatedTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_tx_validated_total",
		Help: "cumulative number of transactions that passed Stage-3 constraint validation on this node (one increment per tx)",
	})
	p.txConfirmedTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_tx_confirmed_total",
		Help: "cumulative number of transactions confirmed in the latest reliable branch (LRB). On each observed LRB advance to a higher slot, lrb.NumConfirmedTransactions (per-branch slot delta) is added.",
	})

	p.lrbChainInflationTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_lrb_chain_inflation_total",
		Help: "cumulative chain inflation on the latest reliable branch (LRB): supply growth between two LRB samples minus the branch inflation bonus and the mined amount",
	})
	p.lrbSupplyAlerts = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_lrb_supply_alerts_total",
		Help: "LRB samples whose supply growth exceeded the issuance allowance (chain inflation, mining reward and branch bonus over the slots covered); each also logs a [SUPPLY ALERT] warning",
	})
	p.lrbFrozenAlerts = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_lrb_frozen_alerts_total",
		Help: "active sequencers found, by the LRB frozen-coverage check (about once a minute, round robin under a budget), carrying frozen coverage above the delegations frozen to them by more than 1,000 PROX; each also logs a [FROZEN ALERT] warning",
	})
	p.lrbBranchInflationBonusTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_lrb_branch_inflation_bonus_total",
		Help: "cumulative branch inflation bonus of the branches observed as the latest reliable branch (LRB)",
	})
	p.lrbParentNotHeaviest = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_lrb_parent_not_heaviest_total",
		Help: "branches of the latest reliable branch (LRB) lineage whose parent is not the branch with the most classical coverage of its slot; each also logs a [shared score] line",
	})
	p.mineRemaining = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_mine_remaining",
		Help: "remaining mintable amount R on the fair-launch mine chain in the latest reliable branch (LRB)",
	})
	p.mineAmountTotal = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_mine_amount_total",
		Help: "cumulative amount mined on the fair-launch mine chain: the decrease of the remaining mintable amount R observed on the latest reliable branch (LRB)",
	})
	p.mineDifficulty = prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "proxima_mine_difficulty",
		Help: "difficulty B in bits carried by the fair-launch mine chain in the latest reliable branch (LRB)",
	})

	p.MetricsRegistry().MustRegister(
		p.lrbCoverage,
		p.lrbNumSeq,
		p.lrbSlotsBehind,
		p.lrbSupply,
		p.pastConeSize,
		p.numTxDependencies,
		p.counterTxDependencies,
		p.diskSpace,
		p.validationTimeNs,
		p.validationNumUTXO,
		p.branchInflationBonus,
		p.branchMutations,
		p.branchCounter,
		p.txValidatedTotal,
		p.txConfirmedTotal,
		p.lrbChainInflationTotal,
		p.lrbSupplyAlerts,
		p.lrbFrozenAlerts,
		p.lrbBranchInflationBonusTotal,
		p.lrbParentNotHeaviest,
		p.mineRemaining,
		p.mineAmountTotal,
		p.mineDifficulty,
	)
}

func (p *ProximaNode) EvidencePastConeSize(sz int) {
	p.pastConeSize.Set(float64(sz))
}

func (p *ProximaNode) EvidenceNumberOfTxDependencies(n int) {
	p.numTxDependencies.Set(float64(n))
	p.counterTxDependencies.Add(float64(n))
}

func (p *ProximaNode) DurationSinceLastMessageFromPeer() time.Duration {
	return p.peers.DurationSinceLastMessageFromPeer()
}

func (p *ProximaNode) IsConnectedToNetwork() bool {
	return p.peers.IsConnectedToNetwork()
}

func (p *ProximaNode) EvidenceTxValidationStats(took time.Duration, numIn, numOut int) {
	p.validationTimeNs.Set(float64(took.Nanoseconds()))
	p.validationNumUTXO.Set(float64(numIn + numOut))
	p.txValidatedTotal.Inc()
}

func (p *ProximaNode) EvidenceBranchInflationBonus(ib uint64) {
	p.branchInflationBonus.Set(float64(ib))
}

func (p *ProximaNode) EvidenceBranchMutations(numMutations int) {
	p.branchMutations.Add(float64(numMutations))
	p.branchCounter.Inc()
}

func (p *ProximaNode) CheckTxSenderConfig() (checkSeq, checkNonSeq bool) {
	// in tests it may be differently to avoid problems with reusing private keys
	return true, true
}

// IsVertexReferencedBySequencer returns true if the vertex is referenced by the sequencer's
// tippool, backlog, or own milestones. Returns false if no sequencer is running.
func (p *ProximaNode) IsVertexReferencedBySequencer(vid *vertex.WrappedTx) bool {
	if p.sequencer == nil {
		return false
	}
	// check tippool (workflow-level)
	if p.workflow.IsVertexReferencedInTippool(vid) {
		return true
	}
	// check own milestones and backlog (sequencer-level)
	return p.sequencer.IsVertexReferenced(vid)
}

// TxLogger returns the transaction logger module.
func (p *ProximaNode) TxLogger() *txlogger.TxLoggerModule {
	return p.txLogger
}

// LogTx logs a message for the given transaction(s) with the specified clock timestamp.
// No-op if txLogger is nil or disabled.
func (p *ProximaNode) LogTx(clockTs time.Time, msg string, txid ...base.TransactionID) {
	if p.txLogger != nil {
		p.txLogger.TxLog(clockTs, msg, txid...)
	}
}

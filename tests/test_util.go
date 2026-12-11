package tests

import (
	"context"
	"crypto/ed25519"
	"fmt"
	"github.com/lunfardo314/easyfl"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/core_modules/tippool"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/core/workflow"
	"github.com/lunfardo314/proxima/examples/exhelp"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/utxodb"
	"github.com/lunfardo314/proxima/peering"
	"github.com/lunfardo314/proxima/sequencer"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/sequencer/v3"
	"github.com/lunfardo314/proxima/txstore"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/testutil"
	"github.com/lunfardo314/proxima/util/testutil/inittest"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

// testSequencer is the interface that the sequencer satisfies for testing purposes.
type testSequencer interface {
	Start()
	Stop()
	SequencerID() base.ChainID
	OnMilestoneSubmittedVID(func(ms *vertex.WrappedTx))
	OnExitOnce(func())
}

// newTestSequencer creates a sequencer instance.
func newTestSequencer(env *workflow.Workflow, seqID base.ChainID, controllerKey ed25519.PrivateKey, opts ...sequencer.ConfigOption) (testSequencer, error) {
	return newTestSequencerOfVersion("v3", env, seqID, controllerKey, opts...)
}

// newTestSequencerOfVersion creates a sequencer of the named version (v3).
func newTestSequencerOfVersion(version string, env *workflow.Workflow, seqID base.ChainID, controllerKey ed25519.PrivateKey, opts ...sequencer.ConfigOption) (testSequencer, error) {
	// disable throttle in tests to prevent budget cuts under test-suite CPU load
	opts = append(opts, sequencer.WithDisableThrottle)
	// tests bootstrap small/empty networks that never become "synced" — force-start
	// so the sequencer does not block waiting for sync (the production default).
	opts = append(opts, sequencer.WithDoNotWaitForSync)
	switch version {
	case "v3":
		return v3.New(env, seqID, controllerKey, opts...)
	}
	return nil, fmt.Errorf("unknown sequencer version '%s'", version)
}

type workflowDummyEnvironment struct {
	*global.Global
	stateStore   global.Store
	txBytesStore global.TxBytesStore
	root         common.VCommitment
	// lrbFromStore makes GetLatestReliableBranch answer from the state store, as a node does,
	// instead of nil; a test that submits mine transits through the input queue needs it,
	// since the queue validates a transit only against a predecessor it can prove
	lrbFromStore atomic.Bool
	// answerPull, when set, answers a pull as a peer would; without it a pull goes unanswered
	answerPull func(txid base.TransactionID)
	// pullRepeat and pullAttempts, when set, replace the node's pull parameters, so a test reaches
	// the pull deadline in a second instead of a minute
	pullRepeat   time.Duration
	pullAttempts int
}

func (w *workflowDummyEnvironment) TxPullParameters() (time.Duration, int) {
	if w.pullAttempts > 0 {
		return w.pullRepeat, w.pullAttempts
	}
	return w.Global.TxPullParameters()
}

func (w *workflowDummyEnvironment) StateStore() global.Store {
	return w.stateStore
}

func (w *workflowDummyEnvironment) TxBytesStore() global.TxBytesStore {
	return w.txBytesStore
}

// GetTxBytes has no writer cache in front of the test store
func (w *workflowDummyEnvironment) GetTxBytes(txid *base.TransactionID) []byte {
	return w.txBytesStore.GetTxBytes(txid)
}

func (w *workflowDummyEnvironment) GetOracleData(branch base.TransactionID) []byte {
	if s, ok := w.txBytesStore.(global.OracleDataStore); ok {
		return s.GetOracleData(&branch)
	}
	return nil
}

func (w *workflowDummyEnvironment) PullFromPeers(txid base.TransactionID) int {
	if w.answerPull != nil {
		w.answerPull(txid)
		return 1
	}
	w.Log().Warnf(">>>>>> PullFromPeers not implemented: %s", txid.StringShort())
	return 0
}

func (w *workflowDummyEnvironment) EvidencePastConeSize(_ int) {}

func (w *workflowDummyEnvironment) EvidenceBranchMutations(_ int) {}

func (w *workflowDummyEnvironment) EvidenceNumberOfTxDependencies(_ int) {}

// GetOwnSequencerID returns nil in test environment.
// This disables the nonseq_attach sequencer target filter, letting all non-pulled non-seq txs pass.
func (w *workflowDummyEnvironment) GetOwnSequencerID() *base.ChainID {
	return nil
}

func (w *workflowDummyEnvironment) GetEarliestBranchIDs() []base.TransactionID {
	return []base.TransactionID{base.GenesisTransactionID()}
}

func (w *workflowDummyEnvironment) GetSnapshotFilePaths() ([]string, error) {
	return nil, fmt.Errorf("not available in test environment")
}

func (w *workflowDummyEnvironment) DurationSinceLastMessageFromPeer() time.Duration {
	return 0
}

func (w *workflowDummyEnvironment) IsConnectedToNetwork() bool {
	return true
}

func (w *workflowDummyEnvironment) SelfPeerID() peer.ID {
	return "self"
}

func (wrk *workflowDummyEnvironment) GetKnownLatestMilestonesJSONAble() map[string]tippool.LatestSequencerTipDataJSONAble {
	return nil
}

func (p *workflowDummyEnvironment) GetLatestReliableBranch() (ret *multistate.BranchData) {
	if p.lrbFromStore.Load() {
		return multistate.FindLatestReliableBranch(p.stateStore)
	}
	return nil
}

func (p *workflowDummyEnvironment) LatestBranchSlot() uint32 {
	return 0
}

func (p *workflowDummyEnvironment) BranchDataForSlot(uint32) []*multistate.BranchData {
	return nil
}

func (p *workflowDummyEnvironment) GetNodeInfo() *global.NodeInfo {
	return nil
}

func (p *workflowDummyEnvironment) GetPeersInfo() *api.PeersInfo {
	return nil
}

func (p *workflowDummyEnvironment) GetConnectivityMap() *api.ConnectivityMap {
	return nil
}

func (p *workflowDummyEnvironment) GetConnectivityMatrix() *api.ConnectivityMatrix {
	return nil
}

// OnNewMiningTx: the dummy environment posts no mine-chain transits.
func (p *workflowDummyEnvironment) OnNewMiningTx(func(*workflow.NewMiningTxEventData) bool) {}

func (p *workflowDummyEnvironment) GetSyncInfo() *api.SyncInfo {
	return nil
}

func (p *workflowDummyEnvironment) LatestReliableState() (multistate.SugaredStateReader, error) {
	if p.lrbFromStore.Load() {
		// as a node does: the state of the latest reliable branch, an error while there is none
		lrb := multistate.FindLatestReliableBranch(p.stateStore)
		if lrb == nil {
			return multistate.SugaredStateReader{}, fmt.Errorf("no latest reliable branch yet")
		}
		rdr, err := multistate.NewReadable(p.stateStore, lrb.Root, 0)
		if err != nil {
			return multistate.SugaredStateReader{}, err
		}
		return multistate.MakeSugared(rdr), nil
	}
	return multistate.MakeSugared(multistate.MustNewReadable(p.stateStore, p.root, 0)), nil
}

func (p *workflowDummyEnvironment) CheckTransactionInLRB(_ base.TransactionID, _ int) (lrbid base.TransactionID, foundAtDepth int) {
	panic("not implemented")
}

func (p *workflowDummyEnvironment) QueryTxIDStatusJSONAble(_ *base.TransactionID) vertex.TxIDStatusJSONAble {
	return vertex.TxIDStatusJSONAble{}
}

func (p *workflowDummyEnvironment) SubmitTxBytesFromAPI(_ []byte) {
}

func (p *workflowDummyEnvironment) EvidenceTxValidationStats(_ time.Duration, _, _ int) {
}

func (p *workflowDummyEnvironment) EvidenceBranchInflationBonus(_ uint64) {
}

func (p *workflowDummyEnvironment) CheckTxSenderConfig() (checkSeq, checkNonSeq bool) {
	return false, true
}

func (p *workflowDummyEnvironment) IsVertexReferencedBySequencer(_ *vertex.WrappedTx) bool {
	return false
}

// TxLog methods for api/server environment interface
func (p *workflowDummyEnvironment) TxLogEnable(_ global.TxLogLevel) {}

func (p *workflowDummyEnvironment) TxLogGet(_ []byte, _ ...int) ([]global.TxLogRecord, error) {
	return nil, nil
}

func (p *workflowDummyEnvironment) TxLogIterate(_ time.Time, _ func(rec global.TxLogRecord)) error {
	return nil
}

func (p *workflowDummyEnvironment) TxLogIsEnabled() bool {
	return false
}

func (p *workflowDummyEnvironment) TxLogLevel() global.TxLogLevel {
	return global.TxLogLevelOff
}

func (p *workflowDummyEnvironment) TxLogOnOffAPIEnabled() bool {
	return false
}

func newWorkflowDummyEnvironment(stateStore global.Store, txStore global.TxBytesStore) *workflowDummyEnvironment {
	ret := &workflowDummyEnvironment{
		Global:       global.NewDefault(),
		stateStore:   stateStore,
		txBytesStore: txStore,
	}
	return ret
}

type workflowTestData struct {
	t                      *testing.T
	env                    *workflowDummyEnvironment
	wrk                    *workflow.Workflow
	txStore                global.TxBytesStore
	bootstrapChainID       base.ChainID
	originBranchTxid       base.TransactionID
	distributionBranchTxID base.TransactionID
	distributionBranchTx   *transaction.Transaction
	privKey                ed25519.PrivateKey
	addr                   ledger.SigLock
	privKeyAux             ed25519.PrivateKey
	addrAux                ledger.SigLock
	privKeyFaucet          ed25519.PrivateKey
	addrFaucet             ledger.SigLock
	forkOutput             *ledger.OutputWithID
	auxOutput              *ledger.OutputWithID
	faucetOutput           *ledger.OutputWithID
	remainderOutput        *ledger.OutputWithID
	txBytesConflicting     [][]byte
	conflictingOutputs     []*ledger.OutputWithID
	chainOrigins           []*ledger.OutputWithChainID
	pkController           []ed25519.PrivateKey
	// chainOriginTxs holds the sequencer chain-origin transactions, one
	// per produced chain. Each is its own sequencer tx (single sequencer
	// output, endorses distributionBranchTxID) — that's required by the
	// sequencer-constraint-at-origin rule: a sequencer chain origin tx
	// can only produce ONE sequencer chain.
	chainOriginTxs []*transaction.Transaction
	seqChain       [][]*transaction.Transaction
	transferChain  []*transaction.Transaction
	bootstrapSeq   testSequencer
	sequencers     []testSequencer
	// seqVersions, when set, is the version of each sequencer started by
	// startSequencersWithTimeout, cycled; v3 otherwise
	seqVersions []string
	// seqOptions are added to the options of every sequencer started by startSequencersWithTimeout
	seqOptions []sequencer.ConfigOption
}

type longConflictTestData struct {
	workflowTestData
	txSequences     [][][]byte
	txs             [][]*transaction.Transaction
	terminalOutputs []*ledger.OutputWithID
}

const (
	// scaled to the fair-launch genesis supply (InitialSupply = 10^14, one tenth
	// of the target base supply): a multi-chain distribution must fit under it
	initBalance = 1_000_000_000_000
	// the bootstrap sequencer is seeded with the default minimum fee, so a
	// tag-along below it is never consumed; untyped, since the tests mix it
	// into int and uint64 arithmetic
	tagAlongFee = 100_000
)

func init() {
	util.Assertf(tagAlongFee == seqdata.DefaultMinimumFee, "the test tag-along fee must follow the sequencer's default minimum fee")
}

func initWorkflowTest(t *testing.T, nChains int, startPruner ...bool) *workflowTestData {
	return initWorkflowTestOnNetwork(t, nChains, txstore.NewSimpleTxBytesStore(common.NewInMemoryKVStore()), peering.NewPeersDummy(), startPruner...)
}

// initWorkflowTestOnNetwork is initWorkflowTest with the node's transaction store and peers given,
// for a test running several nodes in one process
func initWorkflowTestOnNetwork(t *testing.T, nChains int, txStore global.TxBytesStore, peers *peering.Peers, startPruner ...bool) *workflowTestData {
	util.Assertf(nChains > 0, "nChains > 0")
	t.Logf("genesis state id: %s", ledger.L(0).ConstantsString())

	distrib, privKeys, addrs := inittest.GenesisParamsWithPreDistribution(initBalance, uint64(nChains*initBalance+tagAlongFee), initBalance)
	ret := &workflowTestData{
		t:             t,
		privKey:       privKeys[0],
		addr:          addrs[0],
		privKeyAux:    privKeys[1],
		addrAux:       addrs[1],
		privKeyFaucet: privKeys[2],
		addrFaucet:    addrs[2],
	}
	t.Logf("genesis addr: %s", ledger.SigLockFromED25519PrivateKey(genesisPrivateKey).String())
	t.Logf("priv key addr: %s", ret.addr.String())
	t.Logf("aux key addr: %s", ret.addrAux.String())
	t.Logf("faucet addr: %s", ret.addrFaucet.String())

	require.True(t, ledger.SigLockMatchesED25519PrivateKey(ret.addr, ret.privKey))

	stateStore := common.NewInMemoryKVStore()
	ret.txStore = txStore

	var genesisRoot common.VCommitment
	ret.bootstrapChainID, genesisRoot = multistate.InitStateStoreFromGlobals(stateStore)
	// a test that lists library upgrades starts as a node does: the upgrades are built, stored
	// and loaded from the state store instead of the in-memory test library
	if len(ledger.Upgrades) > 0 {
		ledger.ResetForTesting()
		require.NoError(t, multistate.InitLedgerFromStore(stateStore))
	}
	txBytes, err := txbuilder_seq.DistributeInitialSupply(stateStore, genesisPrivateKey, distrib)
	require.NoError(t, err)
	_, err = ret.txStore.PersistTxBytes(txBytes)
	require.NoError(t, err)

	ret.distributionBranchTx, err = transaction.ParseWithPartialValidation(txBytes)
	require.NoError(t, err)
	ret.distributionBranchTxID = ret.distributionBranchTx.ID()
	t.Logf("distribution txID: %s", ret.distributionBranchTxID.StringShort())

	ret.faucetOutput = ret.distributionBranchTx.MustProducedOutputWithIDAt(2)
	const printDistributionTx = false
	if printDistributionTx {
		//tx, err := transaction.Parse(txBytes, transaction.MainTxValidationOptions...)
		//require.NoError(t, err)
		genesisState := multistate.MustNewReadable(stateStore, genesisRoot)
		err = ret.distributionBranchTx.SetFullContextWithFetch(genesisState.GetUTXO)
		require.NoError(t, err)
		t.Logf("--------------- distribution tx:\n%s\n--------------", ret.distributionBranchTx.String())
		t.Logf("--------------- faucet output\n%s\n--------------", ret.faucetOutput)
	}

	ret.env = newWorkflowDummyEnvironment(stateStore, ret.txStore)
	if len(startPruner) > 0 && startPruner[0] {
		ret.wrk = workflow.Start(ret.env, peers, workflow.OptionMaxConcurrentAttachers(200))
	} else {
		ret.wrk = workflow.Start(ret.env, peers, workflow.OptionDisableMemDAGGC, workflow.OptionMaxConcurrentAttachers(200))
	}

	t.Logf("bootstrap chain id: %s", ret.bootstrapChainID.String())
	t.Logf("origin branch txid: %s", ret.originBranchTxid.StringShort())

	for i := range distrib {
		t.Logf("distributed %s -> %s", util.Th(distrib[i].Balance), distrib[i].Lock.String())
	}
	return ret
}

// initWorkflowTestWithAuxBalance is like initWorkflowTest but with an explicit auxiliary address balance.
// Used when chain origins need non-uniform amounts that don't fit the standard nChains*initBalance formula.
func initWorkflowTestWithAuxBalance(t *testing.T, auxBalance uint64, startPruner ...bool) *workflowTestData {
	t.Logf("genesis state id: %s", ledger.L(0).ConstantsString())

	distrib, privKeys, addrs := inittest.GenesisParamsWithPreDistribution(initBalance, auxBalance, initBalance)
	ret := &workflowTestData{
		t:             t,
		privKey:       privKeys[0],
		addr:          addrs[0],
		privKeyAux:    privKeys[1],
		addrAux:       addrs[1],
		privKeyFaucet: privKeys[2],
		addrFaucet:    addrs[2],
	}
	t.Logf("genesis addr: %s", ledger.SigLockFromED25519PrivateKey(genesisPrivateKey).String())
	t.Logf("aux key addr: %s (balance: %s)", ret.addrAux.String(), util.Th(auxBalance))

	require.True(t, ledger.SigLockMatchesED25519PrivateKey(ret.addr, ret.privKey))

	stateStore := common.NewInMemoryKVStore()
	ret.txStore = txstore.NewSimpleTxBytesStore(common.NewInMemoryKVStore())

	var genesisRoot common.VCommitment
	ret.bootstrapChainID, genesisRoot = multistate.InitStateStoreFromGlobals(stateStore)
	// a test that lists library upgrades starts as a node does: the upgrades are built, stored
	// and loaded from the state store instead of the in-memory test library
	if len(ledger.Upgrades) > 0 {
		ledger.ResetForTesting()
		require.NoError(t, multistate.InitLedgerFromStore(stateStore))
	}
	txBytes, err := txbuilder_seq.DistributeInitialSupply(stateStore, genesisPrivateKey, distrib)
	require.NoError(t, err)
	_, err = ret.txStore.PersistTxBytes(txBytes)
	require.NoError(t, err)

	ret.distributionBranchTx, err = transaction.ParseWithPartialValidation(txBytes)
	require.NoError(t, err)
	ret.distributionBranchTxID = ret.distributionBranchTx.ID()
	t.Logf("distribution txID: %s", ret.distributionBranchTxID.StringShort())

	ret.faucetOutput = ret.distributionBranchTx.MustProducedOutputWithIDAt(2)

	ret.env = newWorkflowDummyEnvironment(stateStore, ret.txStore)
	_ = genesisRoot
	if len(startPruner) > 0 && startPruner[0] {
		ret.wrk = workflow.Start(ret.env, peering.NewPeersDummy(), workflow.OptionMaxConcurrentAttachers(200))
	} else {
		ret.wrk = workflow.Start(ret.env, peering.NewPeersDummy(), workflow.OptionDisableMemDAGGC, workflow.OptionMaxConcurrentAttachers(200))
	}

	t.Logf("bootstrap chain id: %s", ret.bootstrapChainID.String())
	for i := range distrib {
		t.Logf("distributed %s -> %s", util.Th(distrib[i].Balance), distrib[i].Lock.String())
	}
	return ret
}

// makeChainOrigins creates N sequencer chain origins from the controller's aux
// output in a SINGLE wallet transaction. The aux balance is split equally
// between the chains; leftover dust + tagAlong fee come out as sigLock change.
// Backed by makeChainOriginsBatchTx.
// notBeforePostBranch moves the timestamp of a transaction producing a sequencer output to the
// first tick the ledger allows after the branch of its slot, when it falls before (upgrade 2).
func notBeforePostBranch(ts base.LedgerTime) base.LedgerTime {
	if pbc := ledger.L(ts.Slot).PostBranchConsolidationTicks; !ts.IsSlotBoundary() && ts.Tick < pbc {
		return base.T(ts.Slot, pbc)
	}
	return ts
}

func (td *workflowTestData) makeChainOrigins(n int) {
	if n == 0 {
		return
	}
	rdr := td.wrk.HeaviestStateForLatestTimeSlot()
	oDatas, err := rdr.GetUTXOsForController(td.addrAux.ControllerID())
	require.NoError(td.t, err)
	require.EqualValues(td.t, 1, len(oDatas))

	td.auxOutput, err = oDatas[0].Parse()
	require.NoError(td.t, err)
	td.t.Logf("auxiliary output id: %s", td.auxOutput.IDShort())

	amount := (td.auxOutput.Output.TokenBalance() - tagAlongFee) / uint64(n)
	amounts := make([]uint64, n)
	for i := range amounts {
		amounts[i] = amount
	}
	td.makeChainOriginsBatchTx(amounts)
}

// makeChainOriginsBatchTx builds a SINGLE wallet transaction that produces N
// sequencer chain origin outputs from the aux output. Each origin output carries
// the chain-origin chain constraint + the 2-arg sequencer constraint at slot 4;
// the tx also emits one tag-along output and (optional) sigLock change. The tx
// is a regular wallet tx — no `s` bit, no SetSequencerData, no endorsements. The
// easyfl `sequencer` constraint skips the milestone-index check for origin
// outputs, so a single tx can produce many origins.
func (td *workflowTestData) makeChainOriginsBatchTx(amounts []uint64) {
	n := len(amounts)
	td.chainOrigins = make([]*ledger.OutputWithChainID, n)
	td.chainOriginTxs = make([]*transaction.Transaction, 0, 1)

	source := td.auxOutput
	srcAddr := td.addrAux
	srcPriv := td.privKeyAux

	txb := exhelp.New()
	_, _, err := txb.ConsumeOutputsNoUnlock(source)
	require.NoError(td.t, err)
	txb.PutSignatureUnlock(0)

	ts := source.ID.Timestamp().AddTicks(int(ledger.L(0).TransactionPace))
	if ts.IsSlotBoundary() {
		ts = ts.AddTicks(1)
	}
	ts = notBeforePostBranch(ts)

	// chain origins: coverageDelta starts at 0.
	seqC := ledger.NewSequencerConstraint(0)

	totalOrigins := uint64(0)
	chainIndices := make([]byte, n)
	for i, amt := range amounts {
		out := ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithAmounts(int64(amt)).WithLock(srcAddr)
			o.MustPushConstraint(ledger.NewChainOrigin(ts.Slot).Bytes())
			o.MustPushConstraint(seqC.Bytes())
			// the sequencer's parameters (empty) and the extension element of library upgrade 7, with
			// no bid: required on every sequencer output under the upgrade, plain data before it
			o.MustPushConstraint(easyfl.InlineDataBytecode([]byte("{}")))
			o.MustPushConstraint(ledger.SeqExtensionBytecode(nil, srcPriv.Public().(ed25519.PublicKey)))
		})
		idx, err := txb.ProduceOutput(out)
		require.NoError(td.t, err)
		chainIndices[i] = idx
		totalOrigins += amt
	}

	tagAlong := ledger.NewTagAlongOutput(tagAlongFee, td.bootstrapChainID,
		base.HolderID(ledger.SigLockFromED25519PrivateKey(srcPriv)))
	_, err = txb.ProduceOutput(tagAlong)
	require.NoError(td.t, err)

	change := source.Output.TokenBalance() - totalOrigins - tagAlongFee
	require.LessOrEqual(td.t, totalOrigins+tagAlongFee, source.Output.TokenBalance(),
		"not enough source balance to fund %d origins + tagAlong fee", n)
	if change > 0 {
		_, err = txb.ProduceOutput(ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithAmounts(int64(change)).WithLock(srcAddr)
		}))
		require.NoError(td.t, err)
	}

	txb.SetTimestamp(ts)
	txb.ComputeInputCommitment()
	txb.SignED25519(srcPriv)

	tx, err := transaction.ParseWithPartialValidation(txb.Bytes())
	require.NoError(td.t, err)
	td.chainOriginTxs = append(td.chainOriginTxs, tx)

	for i, idx := range chainIndices {
		oid, err := base.NewOutputID(tx.ID(), idx)
		require.NoError(td.t, err)
		producedOut, err := tx.ProducedOutputWithIDAt(idx)
		require.NoError(td.t, err)
		chainOut, err := producedOut.AsChainOutput()
		require.NoError(td.t, err)
		td.chainOrigins[i] = chainOut
		td.t.Logf("chain origin %s : %s, lock: %s",
			oid.StringShort(), chainOut.ChainID.String(), chainOut.Output.Lock().String())
	}
}

// makeChainOriginsWithAmounts creates sequencer chain origins from the aux
// output with specified amounts per chain in a single wallet tx. The aux
// balance must equal sum(amounts) + tagAlongFee. See makeChainOriginsBatchTx.
func (td *workflowTestData) makeChainOriginsWithAmounts(amounts []uint64) {
	n := len(amounts)
	if n == 0 {
		return
	}
	rdr := td.wrk.HeaviestStateForLatestTimeSlot()
	oDatas, err := rdr.GetUTXOsForController(td.addrAux.ControllerID())
	require.NoError(td.t, err)
	require.EqualValues(td.t, 1, len(oDatas))

	td.auxOutput, err = oDatas[0].Parse()
	require.NoError(td.t, err)
	td.t.Logf("auxiliary output id: %s, balance: %s", td.auxOutput.IDShort(), util.Th(td.auxOutput.Output.TokenBalance()))

	td.makeChainOriginsBatchTx(amounts)
}

func initWorkflowTestWithConflicts(t *testing.T, nConflicts int, nChains int, targetLockChain bool) *workflowTestData {
	ret := initWorkflowTest(t, nChains)

	ret.pkController = make([]ed25519.PrivateKey, nConflicts)
	for i := range ret.pkController {
		ret.pkController[i] = ret.privKey
	}

	err := ret.wrk.EnsureLatestBranches()
	require.NoError(t, err)
	t.Logf("%s", ret.wrk.Info())

	rdr := ret.wrk.HeaviestStateForLatestTimeSlot()
	bal, _ := multistate.BalanceOnLock(rdr, ret.addr.ControllerID())
	require.EqualValues(t, initBalance, int(bal))

	oDatas, err := rdr.GetUTXOsForController(ret.addr.ControllerID())
	require.NoError(t, err)
	require.EqualValues(t, 1, len(oDatas))

	ret.forkOutput, err = oDatas[0].Parse()
	require.NoError(t, err)
	require.EqualValues(t, initBalance, int(ret.forkOutput.Output.TokenBalance()))
	t.Logf("forked output:\n%s", ret.forkOutput.LinesSource("      ").String())

	oDatas, err = rdr.GetUTXOsForController(ret.addrAux.ControllerID())
	require.NoError(t, err)
	require.EqualValues(t, 1, len(oDatas))

	ret.auxOutput, err = oDatas[0].Parse()
	require.NoError(t, err)
	require.EqualValues(t, initBalance, int(ret.forkOutput.Output.TokenBalance()))
	t.Logf("auxiliary output id: %s", ret.forkOutput.IDShort())

	ret.txBytesConflicting = make([][]byte, nConflicts)

	ts := ret.forkOutput.Timestamp().AddTicks(int(ledger.L(0).TransactionPace))
	td := utxodb.NewTransferData(ret.privKey, ret.addr, ts).
		MustWithInputs(ret.forkOutput)

	require.True(t, base.ValidTime(td.Timestamp))

	for i := 0; i < nConflicts; i++ {
		td.WithAmount(uint64(10_000_000_000 + i))
		if targetLockChain {
			td.WithTargetLock(ledger.ChainLockFromChainID(ret.bootstrapChainID))
		} else {
			td.WithTargetLock(ret.addr)
		}
		ret.txBytesConflicting[i], err = utxodb.MakeTransferTransaction(td)
		require.NoError(t, err)
	}
	require.EqualValues(t, nConflicts, len(ret.txBytesConflicting))

	ret.conflictingOutputs = make([]*ledger.OutputWithID, nConflicts)
	for i := range ret.conflictingOutputs {
		tx, err := transaction.ParseWithPartialValidation(ret.txBytesConflicting[i])
		require.NoError(t, err)
		t.Logf("conflicting tx ts: %s", tx.Timestamp().String())
		ret.conflictingOutputs[i] = tx.MustProducedOutputWithIDAt(1)
		require.EqualValues(t, 10_000_000_000+i, int(ret.conflictingOutputs[i].Output.TokenBalance()))
	}
	return ret
}

func (td *workflowTestData) stop() {
	td.env.Stop()
}

func (td *workflowTestData) waitStop(timeout ...time.Duration) {
	td.env.WaitAllWorkProcessesStop(timeout...)
}

func (td *workflowTestData) stopAndWait(timeout ...time.Duration) bool {
	td.env.Stop()
	return td.env.WaitAllWorkProcessesStop(timeout...)
}

func (td *longConflictTestData) makeSeqBeginnings(withConflictingFees bool) {
	util.Assertf(len(td.chainOrigins) == len(td.conflictingOutputs), "td.chainOrigins)==len(td.conflictingOutputs)")
	td.seqChain = make([][]*transaction.Transaction, len(td.chainOrigins))

	// All seqChain[i][0] share a unified timestamp = max(latest chain
	// origin, latest extra input) + paceSeq. This keeps downstream
	// makeSeqChains's strict-monotonicity-of-endorsements arithmetic
	// working even though chain origins are now staggered (one
	// sequencer tx per origin).
	unifiedTs := base.NilLedgerTime
	for i, chainOrigin := range td.chainOrigins {
		unifiedTs = base.MaximumTime(unifiedTs, chainOrigin.Timestamp())
		if withConflictingFees {
			unifiedTs = base.MaximumTime(unifiedTs, td.terminalOutputs[i].Timestamp())
		}
	}
	unifiedTs = notBeforePostBranch(unifiedTs.AddTicks(int(ledger.L(0).TransactionPaceSequencer)))

	var additionalIn []*ledger.OutputWithID
	for i, chainOrigin := range td.chainOrigins {
		if withConflictingFees {
			additionalIn = []*ledger.OutputWithID{td.terminalOutputs[i]}
		} else {
			additionalIn = nil
		}

		td.seqChain[i] = make([]*transaction.Transaction, 0)
		txBytes, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
			SeqName:          "1",
			ChainInput:       chainOrigin,
			Timestamp:        unifiedTs,
			Endorsements:     []base.TransactionID{td.distributionBranchTxID},
			SignatureType:    base.SignatureTypeED25519,
			PrivateKey:       td.privKeyAux,
			PublicKey:        td.privKeyAux.Public().(ed25519.PublicKey),
			AdditionalInputs: additionalIn,
		})
		require.NoError(td.t, err)
		tx, err := transaction.ParseWithPartialValidation(txBytes)
		require.NoError(td.t, err)
		td.seqChain[i] = append(td.seqChain[i], tx)
	}
}

func (td *longConflictTestData) makeSeqChains(howLong int) {
	for i := 0; i < howLong; i++ {
		for seqNr := range td.seqChain {
			endorsedSeqNr := (seqNr + 1) % len(td.seqChain)
			endorse := td.seqChain[endorsedSeqNr][i].ID()
			txBytesSeq, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
				SeqName:       fmt.Sprintf("seq%d", seqNr),
				ChainInput:    td.seqChain[seqNr][i].SequencerOutput().MustAsChainOutput(),
				Timestamp:     td.seqChain[seqNr][i].Timestamp().AddTicks(int(ledger.L(0).TransactionPaceSequencer)),
				Endorsements:  util.List(endorse),
				SignatureType: base.SignatureTypeED25519,
				PrivateKey:    td.privKeyAux,
				PublicKey:     td.privKeyAux.Public().(ed25519.PublicKey),
			})
			require.NoError(td.t, err)
			tx, err := transaction.ParseWithPartialValidation(txBytesSeq)
			require.NoError(td.t, err)
			td.seqChain[seqNr] = append(td.seqChain[seqNr], tx)
		}
	}
}

func (td *longConflictTestData) makeSlotTransactions(howLongChain int, extendBegin []*transaction.Transaction) [][]*transaction.Transaction {
	ret := make([][]*transaction.Transaction, len(extendBegin))
	var extend *ledger.OutputWithChainID
	var endorse base.TransactionID
	var ts base.LedgerTime

	for i := 0; i < howLongChain; i++ {
		for seqNr := range ret {
			if i == 0 {
				ret[seqNr] = make([]*transaction.Transaction, 0)
				extend = extendBegin[seqNr].SequencerOutput().MustAsChainOutput()
				endorseIdx := (seqNr + 1) % len(extendBegin)
				endorse = extendBegin[endorseIdx].ID()
			} else {
				extend = ret[seqNr][i-1].SequencerOutput().MustAsChainOutput()
				endorseIdx := (seqNr + 1) % len(extendBegin)
				endorse = ret[endorseIdx][i-1].ID()
			}
			ts = base.MaximumTime(endorse.Timestamp(), extend.Timestamp()).AddTicks(int(ledger.L(0).TransactionPaceSequencer))

			txBytes, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
				SeqName:       fmt.Sprintf("seq%d", i),
				ChainInput:    extend,
				Timestamp:     ts,
				Endorsements:  util.List(endorse),
				SignatureType: base.SignatureTypeED25519,
				PrivateKey:    td.privKeyAux,
				PublicKey:     td.privKeyAux.Public().(ed25519.PublicKey),
			})
			require.NoError(td.t, err)
			tx, err := transaction.ParseWithPartialValidation(txBytes)
			require.NoError(td.t, err)
			ret[seqNr] = append(ret[seqNr], tx)
			td.t.Logf("%3d  %s", seqNr, tx.IDShortString())
		}
	}

	return ret
}

func (td *longConflictTestData) makeSlotTransactionsWithTagAlong(howLongChain int, extendBegin []*transaction.Transaction, _ ...bool) [][]*transaction.Transaction {
	ret := make([][]*transaction.Transaction, len(extendBegin))
	var extend *ledger.OutputWithChainID
	var endorse base.TransactionID
	var ts base.LedgerTime

	if td.remainderOutput == nil {
		td.transferChain = make([]*transaction.Transaction, 0)
		td.remainderOutput = td.conflictingOutputs[0]
	}
	var txSpend *transaction.Transaction

	for i := 0; i < howLongChain; i++ {
		for seqNr := range ret {
			txSpend = td.spendToChain(td.remainderOutput, td.chainOrigins[seqNr].ChainID)
			util.Assertf(txSpend.NumProducedOutputs() == 2, "txSpend.NumProducedOutputs() == 2")
			td.transferChain = append(td.transferChain, txSpend)

			td.remainderOutput = txSpend.MustProducedOutputWithIDAt(0)
			transferOut := txSpend.MustProducedOutputWithIDAt(1)

			if i == 0 {
				ret[seqNr] = make([]*transaction.Transaction, 0)
				extend = extendBegin[seqNr].SequencerOutput().MustAsChainOutput()
				endorseIdx := (seqNr + 1) % len(extendBegin)
				endorse = extendBegin[endorseIdx].ID()
			} else {
				extend = ret[seqNr][i-1].SequencerOutput().MustAsChainOutput()
				endorseIdx := (seqNr + 1) % len(extendBegin)
				endorse = ret[endorseIdx][i-1].ID()
			}
			ts = base.MaximumTime(endorse.Timestamp(), extend.Timestamp(), transferOut.Timestamp()).AddTicks(int(ledger.L(0).TransactionPaceSequencer))

			txBytes, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
				SeqName:          fmt.Sprintf("seq%d", i),
				ChainInput:       extend,
				AdditionalInputs: []*ledger.OutputWithID{transferOut},
				Timestamp:        ts,
				Endorsements:     util.List(endorse),
				SignatureType:    base.SignatureTypeED25519,
				PrivateKey:       td.privKeyAux,
				PublicKey:        td.privKeyAux.Public().(ed25519.PublicKey),
			})
			require.NoError(td.t, err)
			tx, err := transaction.ParseWithPartialValidation(txBytes)
			require.NoError(td.t, err)
			ret[seqNr] = append(ret[seqNr], tx)
		}
	}

	return ret
}

func (td *longConflictTestData) makeBranch(extend *ledger.OutputWithChainID, prevBranch *transaction.Transaction) *transaction.Transaction {
	td.t.Logf("extendTS: %s, prevBranchTS: %s", extend.Timestamp().String(), prevBranch.Timestamp().String())
	require.True(td.t, extend.Timestamp().After(prevBranch.Timestamp()))

	// Ensure prevBranch + any tag-along transfer chain is in the txstore so the
	// chain tip we're about to attach (inside computeStemAggregates) can solidify
	// its past cone all the way back to its baseline.
	prevBranchID := prevBranch.ID()
	if !td.wrk.TxBytesStore().HasTxBytes(&prevBranchID) {
		_, err := td.wrk.TxBytesStore().PersistTxBytes(prevBranch.Bytes())
		require.NoError(td.t, err)
	}
	for _, tx := range td.transferChain {
		txid := tx.ID()
		if td.wrk.TxBytesStore().HasTxBytes(&txid) {
			continue
		}
		_, err := td.wrk.TxBytesStore().PersistTxBytes(tx.Bytes())
		require.NoError(td.t, err)
	}

	targetTs := extend.Timestamp().NextSlotBoundary()
	stemAggs := computeStemAggregates(td.t, td.wrk, &extend.OutputWithID, prevBranchID, targetTs)

	txBytesBranch, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
		SeqName:        "seq0",
		ChainInput:     extend,
		StemInput:      prevBranch.StemOutput(),
		Timestamp:      targetTs,
		SignatureType:  base.SignatureTypeED25519,
		PrivateKey:     td.privKeyAux,
		PublicKey:      td.privKeyAux.Public().(ed25519.PublicKey),
		StemAggregates: &stemAggs,
	})
	require.NoError(td.t, err)
	tx, err := transaction.ParseWithPartialValidation(txBytesBranch)
	require.NoError(td.t, err)
	return tx
}

// computeStemAggregates returns past-cone-aware stem aggregates suitable for
// MakeSimpleSequencerTransactionParams.StemAggregates when the test builds a
// branch tx whose past cone spans more than one new transaction. It works by
// attaching the chain tip as a non-branch sequencer transaction (no stem, so
// the strict enforceStemValues check at wrap-up doesn't fire), then using the
// production IncrementalAttacher to walk the past cone and report aggregates
// that the milestone attacher will later compute identically when validating
// the branch.
//
// chainTipOut: the chain output the branch will extend
// baselineBranchID: the predecessor branch (i.e. the branch the StemInput points to)
// targetTs: the branch's intended timestamp (slot boundary)
func computeStemAggregates(
	t *testing.T,
	wrk *workflow.Workflow,
	chainTipOut *ledger.OutputWithID,
	baselineBranchID base.TransactionID,
	targetTs base.LedgerTime,
) txbuilder_seq.StemAggregates {
	tipTxid := chainTipOut.ID.TransactionID()
	tipTxBytes := wrk.TxBytesStore().GetTxBytes(&tipTxid)
	require.True(t, len(tipTxBytes) > 0, "chain tip %s must already be in txstore", tipTxid.StringShort())
	tipTx, err := transaction.ParseWithPartialValidation(tipTxBytes)
	require.NoError(t, err)

	var wg sync.WaitGroup
	wg.Add(1)
	vidTip := attacher.AttachTransaction(tipTx, wrk, attacher.WithAttachmentCallback(func(_ *vertex.WrappedTx, _ error) {
		wg.Done()
	}))
	wg.Wait()
	require.EqualValues(t, vertex.Good.String(), vidTip.GetTxStatus().String(),
		"chain tip %s did not attach Good (err: %v)", tipTxid.StringShort(), vidTip.GetError())

	extend := vidTip.SequencerWrappedOutput()
	a, err := attacher.NewIncrementalAttacher("test-stem-aggregates", wrk, targetTs, extend)
	require.NoError(t, err)
	defer a.Close()

	bd := wrk.Branches().Get(baselineBranchID)
	require.NotNil(t, bd, "baseline branch %s not known", baselineBranchID.StringShort())
	require.NotNil(t, bd.Root, "baseline branch %s has nil trie root", baselineBranchID.StringShort())

	// Seed with the branch's own sequencer ID (the tip's sequencer) so numSeq
	// is the final value, matching the verifying attacher (see proposer.go).
	seqID := vidTip.SequencerID.Load()
	require.NotNil(t, seqID, "chain tip %s has no sequencer ID", tipTxid.StringShort())
	vals, ok := a.DAGDeltaValuesInPastCone(*seqID)
	require.True(t, ok, "a sequencer transaction of the past cone has no body")
	numTx, numSeqTx, numSeq := vals.NumTx, vals.NumSeqTx, vals.NumSeq
	return txbuilder_seq.StemAggregates{
		CoverageDelta:            a.CoverageDelta(),
		FrozenCoverageDelta:      a.SequencerFrozenCoverageDelta(),
		BaselineFrozenCoverage:   a.BaselineFrozenCoverage(),
		SlotInflation:            a.SlotInflation(),
		NumConfirmedTransactions: uint32(numTx),
		NumSeqTransactions:       uint32(numSeqTx),
		NumSeq:                   uint32(numSeq),
		BaselineRoot:             bd.Root.Bytes(),
		OracleCommitment:         vals.Oracle.Commitment(),
	}
}

func (td *longConflictTestData) extendToNextSlot(prevSlot [][]*transaction.Transaction, branch *transaction.Transaction) []*transaction.Transaction {
	ret := make([]*transaction.Transaction, len(prevSlot))
	var extendOut *ledger.OutputWithChainID
	var endorse []base.TransactionID

	branchChainID, ok := branch.SequencerOutput().ExtractChainID()
	require.True(td.t, ok)

	for i := range prevSlot {
		// FIXME
		extendOut = prevSlot[i][len(prevSlot[i])-1].SequencerOutput().MustAsChainOutput()
		endorse = []base.TransactionID{branch.ID()}
		if extendOut.ChainID == branchChainID {
			extendOut = branch.SequencerOutput().MustAsChainOutput()
			endorse = nil
		}
		ts := notBeforePostBranch(branch.Timestamp().AddTicks(int(ledger.L(0).TransactionPaceSequencer)))

		txBytes, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
			SeqName:       "seq0",
			ChainInput:    extendOut,
			Timestamp:     ts,
			Endorsements:  endorse,
			SignatureType: base.SignatureTypeED25519,
			PrivateKey:    td.privKeyAux,
			PublicKey:     td.privKeyAux.Public().(ed25519.PublicKey),
		})
		require.NoError(td.t, err)
		ret[i], err = transaction.ParseWithPartialValidation(txBytes)
		require.NoError(td.t, err)
	}
	return ret
}

const transferAmount = 50_000_000

func (td *longConflictTestData) spendToChain(o *ledger.OutputWithID, chainID base.ChainID) *transaction.Transaction {
	txBytes, err := utxodb.MakeSimpleTransferTransaction(utxodb.NewTransferData(td.privKey, td.addr, o.Timestamp().AddTicks(int(ledger.L(0).TransactionPace))).
		WithAmount(transferAmount).
		MustWithInputs(o).
		WithTargetLock(ledger.ChainLockFromChainID(chainID)))
	util.AssertNoError(err)
	tx, err := transaction.ParseWithPartialValidation(txBytes)
	util.AssertNoError(err)

	return tx
}

func (td *workflowTestData) logDAGInfo(verbose ...bool) {
	td.t.Logf("MemDAG INFO:\n%s", td.wrk.Info(verbose...))
	slot, _, _ := td.wrk.LatestBranchSlots()
	td.t.Logf("VERTICES in the latest slot %d\n%s", slot, td.wrk.LinesVerticesInSlotAndAfter(slot).String())
}

func initLongConflictTestData(t *testing.T, nConflicts int, nChains int, howLong int, chainTipToGenesisPrivKey ...bool) *longConflictTestData {
	util.Assertf(nChains == 0 || nChains == nConflicts, "nChains == 0 || nChains == nConflicts")
	ret := &longConflictTestData{
		workflowTestData: *initWorkflowTestWithConflicts(t, nConflicts, nChains, false),
		txSequences:      make([][][]byte, nConflicts),
		txs:              make([][]*transaction.Transaction, nConflicts),
		terminalOutputs:  make([]*ledger.OutputWithID, nConflicts),
	}
	ret.makeChainOrigins(nChains)
	var prev *ledger.OutputWithID
	var err error

	td := &ret.workflowTestData

	for seqNr, originOut := range ret.conflictingOutputs {
		ret.txSequences[seqNr] = make([][]byte, howLong)
		ret.txs[seqNr] = make([]*transaction.Transaction, howLong)
		for i := 0; i < howLong; i++ {
			if i == 0 {
				prev = originOut
			}
			ts := originOut.Timestamp().AddTicks(int(ledger.L(0).TransactionPace) * (i + 1))

			trd := utxodb.NewTransferData(td.privKey, td.addr, ts)
			trd.WithAmount(originOut.Output.TokenBalance())
			trd.MustWithInputs(prev)
			if i < howLong-1 {
				trd.WithTargetLock(td.addr)
			} else {
				if nChains == 0 {
					trd.WithTargetLock(ledger.ChainLockFromChainID(ret.bootstrapChainID))
				} else {
					if i == howLong-1 && len(chainTipToGenesisPrivKey) > 0 && chainTipToGenesisPrivKey[0] {
						trd.WithTargetLock(ledger.SigLockFromED25519PrivateKey(genesisPrivateKey))
					} else {
						trd.WithTargetLock(ledger.ChainLockFromChainID(ret.chainOrigins[seqNr%nChains].ChainID))
					}
				}
			}
			ret.txSequences[seqNr][i], err = utxodb.MakeSimpleTransferTransaction(trd)
			require.NoError(t, err)

			tx, err := transaction.ParseWithPartialValidation(ret.txSequences[seqNr][i])
			require.NoError(t, err)
			ret.txs[seqNr][i] = tx
			prev = tx.MustProducedOutputWithIDAt(0)
			if i == howLong-1 {
				ret.terminalOutputs[seqNr] = prev
			}
		}
	}
	return ret
}

func (td *longConflictTestData) storeTxBytes(txBytesMulti ...[]byte) {
	for _, txBytes := range txBytesMulti {
		_, err := td.wrk.TxBytesStore().PersistTxBytes(txBytes)
		require.NoError(td.t, err)
	}
}

func (td *longConflictTestData) storeTransactions(txs ...*transaction.Transaction) {
	txBytes := make([][]byte, len(txs))
	for i, tx := range txs {
		txBytes[i] = tx.Bytes()
	}
	td.storeTxBytes(txBytes...)
}

func (td *longConflictTestData) attachTxBytes(txBytesMulti ...[]byte) {
	for _, txBytes := range txBytesMulti {
		_, err := attacher.AttachTransactionFromBytes(txBytes, td.wrk)
		require.NoError(td.t, err)
	}
}

func (td *longConflictTestData) attachTransactions(txs ...*transaction.Transaction) {
	for _, tx := range txs {
		attacher.AttachTransaction(tx, td.wrk)
	}
}

// attachChainOriginTxs feeds every sequencer-origin tx into the
// attacher. Returns the first error (if any).
func (td *workflowTestData) attachChainOriginTxs() error {
	for _, tx := range td.chainOriginTxs {
		if _, err := attacher.AttachTransactionFromBytes(tx.Bytes(), td.wrk); err != nil {
			return err
		}
	}
	return nil
}

// persistChainOriginTxs writes every sequencer-origin tx into the
// txstore. Returns the first error (if any).
func (td *workflowTestData) persistChainOriginTxs() error {
	for _, tx := range td.chainOriginTxs {
		if _, err := td.txStore.PersistTxBytes(tx.Bytes()); err != nil {
			return err
		}
	}
	return nil
}

// txBytesInForTestsChainOrigins drives every sequencer-origin tx
// through the workflow's TxBytesInForTests entry. Returns the txid of
// the last one (used as the "chain origins txid" by sequencer-test
// expectations).
func (td *workflowTestData) txBytesInForTestsChainOrigins() (base.TransactionID, error) {
	var last base.TransactionID
	for _, tx := range td.chainOriginTxs {
		id, err := td.wrk.TxBytesInForTests(tx.Bytes())
		if err != nil {
			return base.TransactionID{}, err
		}
		last = id
	}
	return last, nil
}

func (td *longConflictTestData) txBytesToStore() {
	for _, tx := range td.chainOriginTxs {
		_, err := td.txStore.PersistTxBytes(tx.Bytes())
		require.NoError(td.t, err)
	}

	td.storeTxBytes(td.txBytesConflicting...)
	for _, txSeq := range td.txSequences {
		td.storeTxBytes(txSeq...)
	}
}

func (td *longConflictTestData) txBytesAttach() {
	for _, tx := range td.chainOriginTxs {
		_, err := attacher.AttachTransactionFromBytes(tx.Bytes(), td.wrk)
		require.NoError(td.t, err)
	}

	td.attachTxBytes(td.txBytesConflicting...)
	for _, txSeq := range td.txSequences {
		td.attachTxBytes(txSeq...)
	}
}

func (td *longConflictTestData) printTxIDs() {
	td.t.Logf("Origin branch txid: %s", td.originBranchTxid.StringShort())
	td.t.Logf("Distribution txid: %s", td.distributionBranchTxID.StringShort())
	td.t.Logf("Fork output: %s", td.forkOutput.ID.StringShort())
	td.t.Logf("Aux output: %s", td.auxOutput.ID.StringShort())
	td.t.Logf("Conflicting outputs (%d):", len(td.conflictingOutputs))
	for i, o := range td.conflictingOutputs {
		td.t.Logf("%2d: conflicting chain start:\n%s\n%s", i, o.ID.StringShort(), o.Output.Lines("  ").String())
		for j := range td.txs[i] {
			td.t.Logf("      %2d :%s", j, td.txs[i][j].IDShortString())
		}
	}
	td.t.Logf("-------------- Sequencer chains-----------")
	for i, seqChain := range td.seqChain {
		td.t.Logf("seq chain #%d, len = %d", i, len(seqChain))
		for _, tx := range seqChain {
			o := tx.MustProducedOutputAt(0)
			td.t.Logf("       %s\n%s", tx.IDShortString(), o.Lines("  ").String())
		}
	}
}

type spammerParams struct {
	t                 *testing.T
	privateKey        ed25519.PrivateKey
	remainder         *ledger.OutputWithID
	tagAlongSeqID     []base.ChainID
	target            ledger.Lock
	batchSize         int
	pace              int
	maxBatches        int
	sendAmount        uint64
	tagAlongFee       uint64
	spammedTxIDs      []base.TransactionID
	numSpammedBatches int
	perChainID        map[base.ChainID]int
	traceTx           bool
}

func (td *workflowTestData) spamTransfers(par *spammerParams, ctx context.Context) {
	par.numSpammedBatches = 0
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(time.Duration(par.pace*par.batchSize) * ledger.TickDuration()):
		}
		txBytesSeq := makeTransfers(par)

		for _, txBytes := range txBytesSeq {
			var wg sync.WaitGroup
			wg.Add(1)
			txid, err := td.wrk.TxBytesInForTests(txBytes)
			require.NoError(td.t, err)
			par.spammedTxIDs = append(par.spammedTxIDs, txid)
		}
		par.numSpammedBatches++
		if par.maxBatches != 0 && par.numSpammedBatches >= par.maxBatches {
			return
		}
	}
}

func makeTransfers(par *spammerParams) [][]byte {
	if par.perChainID == nil {
		par.perChainID = make(map[base.ChainID]int)
	}
	require.True(par.t, len(par.tagAlongSeqID) > 0)
	sourceAddr := ledger.SigLockFromED25519PrivateKey(par.privateKey)
	var err error
	ret := make([][]byte, par.batchSize)

	for i := 0; i < par.batchSize; i++ {
		ts := base.MaximumTime(ledger.TimeNow(), par.remainder.Timestamp().AddTicks(par.pace))
		if ts.IsSlotBoundary() {
			// LedgerTime is a value: the shifted timestamp has to be assigned
			// back, or the transfer keeps a boundary timestamp and is rejected
			// as a non-branch transaction whenever the clock lands there.
			ts = ts.AddTicks(1)
		}
		seqID := par.tagAlongSeqID[i%len(par.tagAlongSeqID)]
		par.perChainID[seqID] = par.perChainID[seqID] + 1

		tData := utxodb.NewTransferData(par.privateKey, sourceAddr, ts).
			MustWithInputs(par.remainder).
			WithTargetLock(par.target).
			WithAmount(par.sendAmount)

		if i == par.batchSize-1 {
			tData.WithTagAlong(seqID, par.tagAlongFee)
		}

		ret[i], par.remainder, err = utxodb.MakeSimpleTransferTransactionWithRemainder(tData)
		util.AssertNoError(err)

		tx, err := transaction.ParseWithPartialValidation(ret[i])
		require.NoError(par.t, err)
		tagAlongOuts := tx.ProducedTagAlongOutputs()

		if i == par.batchSize-1 {
			require.EqualValues(par.t, 1, len(tagAlongOuts))
			require.EqualValues(par.t, tagAlongOuts[0].TargetSequencerID, seqID)
			par.t.Logf("spamTransfers -> %s, tag along: %s", tx.IDShortString(), seqID.StringShort())
		} else {
			par.t.Logf("spamTransfers -> %s", tx.IDShortString())
		}

	}
	return ret
}

type spammerWithdrawCmdParams struct {
	seqID                   base.ChainID
	seqControllerPrivateKey ed25519.PrivateKey
	withdrawAmount          uint64
	pace                    int
	target                  ledger.SigLock
	remainder               *ledger.OutputWithID
	totalWithdrawn          uint64
}

func (td *workflowTestData) startSequencersWithTimeout(maxSlots int, timeout ...time.Duration) {
	var ctx context.Context
	if len(timeout) > 0 {
		ctx, _ = context.WithTimeout(td.env.Ctx(), timeout[0])
	} else {
		ctx = td.env.Ctx()
	}

	td.sequencers = make([]testSequencer, len(td.chainOrigins))
	var err error
	for seqNr := range td.sequencers {
		version := "v3"
		if len(td.seqVersions) > 0 {
			version = td.seqVersions[seqNr%len(td.seqVersions)]
		}
		td.sequencers[seqNr], err = newTestSequencerOfVersion(version, td.wrk, td.chainOrigins[seqNr].ChainID, td.privKeyAux,
			append([]sequencer.ConfigOption{
				sequencer.WithName(fmt.Sprintf("seq%d", seqNr)),
				sequencer.WithPace(5),
				sequencer.WithMaxBranches(maxSlots),
				sequencer.WithProduceBranches, // no-branch is the default now; these tests want branching sequencers
			}, td.seqOptions...)...,
		)
		require.NoError(td.t, err)
		td.sequencers[seqNr].Start()
	}
	go func() {
		<-ctx.Done()
		for _, seq := range td.sequencers {
			seq.Stop()
		}
		td.bootstrapSeq.Stop()
	}()
}

func StartTestEnv() (*workflowDummyEnvironment, *base.TransactionID, error) {
	privKey := genesisPrivateKey
	addr1 := ledger.SigLockFromED25519PrivateKey(testutil.GetTestingPrivateKey(1))
	addr2 := ledger.SigLockFromED25519PrivateKey(testutil.GetTestingPrivateKey(2))
	// Use amounts above minimum storage deposit
	distrib := []ledger.LockBalance{
		{Lock: addr1, Balance: 100_000_000, ChainOrigin: false},
		{Lock: addr2, Balance: 100_000_000, ChainOrigin: false},
		{Lock: addr2, Balance: 100_000_000, ChainOrigin: true},
	}

	stateStore := common.NewInMemoryKVStore()
	_, root := multistate.InitStateStoreFromGlobals(stateStore)
	txBytesStore := txstore.NewSimpleTxBytesStore(common.NewInMemoryKVStore())
	env := newWorkflowDummyEnvironment(stateStore, txBytesStore)
	env.root = root

	workflow.Start(env, peering.NewPeersDummy(), workflow.OptionDisableMemDAGGC, workflow.OptionMaxConcurrentAttachers(200))

	txBytes, err := txbuilder_seq.DistributeInitialSupply(stateStore, privKey, distrib)
	if err != nil {
		return nil, nil, err
	}
	txid, err := txBytesStore.PersistTxBytes(txBytes)
	if err != nil {
		return nil, nil, err
	}

	return env, &txid, err
}

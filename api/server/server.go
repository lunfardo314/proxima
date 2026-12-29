package server

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/api/chain_explorer"
	"github.com/lunfardo314/proxima/api/dag_explorer"
	"github.com/lunfardo314/proxima/api/dagviz"
	"github.com/lunfardo314/proxima/api/holders"
	"github.com/lunfardo314/proxima/api/monitor"
	"github.com/lunfardo314/proxima/api/oracledata"
	"github.com/lunfardo314/proxima/core/core_modules/tippool"
	"github.com/lunfardo314/proxima/core/workflow"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/unitrie/common"
	"github.com/prometheus/client_golang/prometheus"
	"golang.org/x/exp/slices"
)

type (
	environment interface {
		global.NodeGlobal
		GetNodeInfo() *global.NodeInfo
		GetSyncInfo() *api.SyncInfo
		GetPeersInfo() *api.PeersInfo
		GetConnectivityMap() *api.ConnectivityMap
		GetConnectivityMatrix() *api.ConnectivityMatrix
		LatestReliableState() (multistate.SugaredStateReader, error)
		CheckTransactionInLRB(txid base.TransactionID, maxDepth int) (lrbid base.TransactionID, foundAtDepth int)
		SubmitTxBytesFromAPI(txBytes []byte)
		GetLatestReliableBranch() *multistate.BranchData
		LatestBranchSlot() uint32
		BranchDataForSlot(slot uint32) []*multistate.BranchData
		GetEarliestBranchIDs() []base.TransactionID
		// GetSnapshotFilePaths lists the snapshot files, newest first
		GetSnapshotFilePaths() ([]string, error)
		StateStore() global.Store
		TxBytesStore() global.TxBytesStore
		// GetTxBytes reads through the txstore writer's cache: the store itself
		// lags attachment by the writer's flush delay
		GetTxBytes(txid *base.TransactionID) []byte
		// GetOracleData returns a branch's oracle data, nil when the node has none
		GetOracleData(branch base.TransactionID) []byte
		GetKnownLatestMilestonesJSONAble() map[string]tippool.LatestSequencerTipDataJSONAble
		OnNewMiningTx(fun func(data *workflow.NewMiningTxEventData) bool)
		// TxLogger methods
		TxLogOnOffAPIEnabled() bool
		TxLogEnable(level global.TxLogLevel)
		TxLogGet(txShortIDPrefix []byte, max ...int) ([]global.TxLogRecord, error)
		TxLogIterate(begin time.Time, fun func(rec global.TxLogRecord)) error
		TxLogIsEnabled() bool
		TxLogLevel() global.TxLogLevel
	}

	server struct {
		*http.Server
		environment
		metrics
		mux    *http.ServeMux
		oracle oracleCache
	}

	metrics struct {
		totalRequests prometheus.Counter
	}
)

const TraceTag = "apiServer"

// uptimeCounter keeps the per-branch lookups of the uptime served with the sequencer list
var uptimeCounter = api.NewUptimeCounter()

// writeResponse writes the response body and treats a write failure as the
// client condition it is (a slow or vanished reader, e.g. past the server's
// WriteTimeout), logging it rather than asserting. Asserting here was a remote
// kill: the response-write assert resolved to a fatal os.Exit, so one slow HTTP
// reader could take the node down.
func (srv *server) writeResponse(w http.ResponseWriter, data []byte) {
	if _, err := w.Write(data); err != nil {
		srv.Log().Warnf("api: response write failed: %v", err)
	}
}

func (srv *server) registerHandlers() {
	// GET request format: '/api/v1/get_ledger_definition?slot=<slot>' (slot optional, defaults to MaxSlot for latest)
	srv.addHandler(api.PathGetLedgerDefinition, srv.getLedgerDefinition)
	// GET request format: '/api/v1/ledger_constants?slot=<slot>' (slot optional, defaults to the active library)
	srv.addHandler(api.PathGetLedgerConstants, srv.getLedgerConstants)
	// GET '/api/v1/get_ledger_time' returns the node's current ledger time {slot, tick, time}
	srv.addHandler(api.PathGetLedgerTime, srv.getLedgerTime)
	// POST request format: '/api/v1/eval'. JSON body {slot, sources: [closed EasyFL formulas]}.
	// See kb/archive/shipped/wallet_eval_api.md.
	srv.addHandler(api.PathEval, srv.eval)
	// Unified state-query endpoint. See kb/archive/shipped/get_outputs.md.
	// GET '/api/v1/get_outputs?index_value=<hex>[&max_outputs=N][&sort_by=timestamp|amount][&sort_order=asc|desc][&for_amount=N][&lock_type=all|sigLock|chainLock|tagAlongMaster|tagAlongTarget|delegateMaster|delegateTarget][&chained=true|false]'
	srv.addHandler(api.PathGetOutputs, srv.getOutputs)
	// GET request format: '/api/v1/get_chain_output?chainid=<hex-encoded chain id>'
	srv.addHandler(api.PathGetChainOutput, srv.getChainOutput)
	// GET request format: '/api/v1/is_known_controller?controller_id=<hex-encoded controller id>'
	srv.addHandler(api.PathIsKnownController, srv.isKnownController)
	// GET request format: '/api/v1/get_output?id=<hex-encoded output id>'
	srv.addHandler(api.PathGetOutput, srv.getOutput)
	// GET '/api/v1/get_cleanable_outputs?[from_chunk=N][&max_outputs=M]' —
	// scans old state for publicly-claimable dust
	srv.addHandler(api.PathGetCleanableOutputs, srv.getCleanableOutputs)
	// POST request format '/api/v1/submit_tx'. Feedback only on parsing error, otherwise async posting
	srv.addHandler(api.PathSubmitTransaction, srv.submitTx)
	// GET sync info from the node '/api/v1/sync_info'
	srv.addHandler(api.PathGetSyncInfo, srv.getSyncInfo)
	// GET node info from the node '/api/v1/node_info'
	srv.addHandler(api.PathGetNodeInfo, srv.getNodeInfo)
	// GET peers info from the node '/api/v1/peers_info'
	srv.addHandler(api.PathGetPeersInfo, srv.getPeersInfo)
	// GET the network connectivity map '/api/v1/get_connectivity_map'
	srv.addHandler(api.PathGetConnectivityMap, srv.getConnectivityMap)
	// GET the derived distance matrix '/api/v1/get_connectivity_matrix'
	srv.addHandler(api.PathGetConnectivityMatrix, srv.getConnectivityMatrix)
	// GET latest reliable branch '/api/v1/get_latest_reliable_branch'
	srv.addHandler(api.PathGetLatestReliableBranch, srv.getLatestReliableBranch)
	// GET oracle data of a branch '/api/v1/get_oracle_data[?branch=<hex txid>]', the LRB's without the parameter
	srv.addHandler(api.PathGetOracleData, srv.getOracleData)
	// GET oracle keys of a branch '/api/v1/get_oracle_keys[?branch=<hex txid>]'
	srv.addHandler(api.PathGetOracleKeys, srv.getOracleKeys)
	// GET values of one oracle key '/api/v1/get_oracle_values?key=<key>[&branch=<hex txid>]'
	srv.addHandler(api.PathGetOracleValues, srv.getOracleValues)
	// GET latest reliable branch '/api/v1/get_snapshot_branch'
	srv.addHandler(api.PathGetEarliestBranchIDs, srv.getEarliestBranchIDs)
	// GET latest reliable branch and check if transaction id is in it '/check_txid_in_lrb?txid=<hex-encoded transaction id>[&max_depth=<max depth in LRB>]'
	srv.addHandler(api.PathCheckTxIDInLRB, srv.checkTxIDIncludedInLRB)
	// GET last milestone list
	srv.addHandler(api.PathGetLastKnownSequencerMilestones, srv.getMilestoneList)
	// GET main chain of branches /get_mainchain?[max=]
	srv.addHandler(api.PathGetMainChain, srv.getMainChain)
	// GET all chains in the LRB /get_all_chains
	srv.addHandler(api.PathGetAllChains, srv.getAllChains)
	// GET all sequencer chains in the LRB /get_sequencers
	srv.addHandler(api.PathGetSequencers, srv.getSequencers)
	// GET sequencer target info /get_sequencer_target_info?chainid=<hex-encoded chain id>
	srv.addHandler(api.PathGetSequencerTargetInfo, srv.getSequencerTargetInfo)
	// GET dashboard for node
	srv.addHandler(api.PathGetDashboard, srv.getDashboard)
	// GET peers dashboard (auto-refreshing peer info page)
	srv.addHandler(api.PathGetPeersDashboard, srv.getPeersDashboard)
	// GET live MemDAG visualizer page
	srv.addHandler(api.PathDAGViz, dagviz.Handler)
	// GET network connectivity visualizer (force-directed graph over the distance matrix)
	srv.addHandler(api.PathNetviz, srv.getNetviz)
	// DAG explorer (browses the txstore DB): HTML page + JSON APIs
	if explorerStore, ok := srv.TxBytesStore().(dag_explorer.TxStore); ok {
		dag_explorer.Register(srv.addHandler, explorerStore)
	} else {
		srv.Log().Warnf("DAG explorer not registered: TxBytesStore does not support prefix iteration")
	}
	// Chain explorer (browses chained accounts in the LRB): HTML page + JSON list API
	chain_explorer.Register(srv.addHandler, srv)
	// Monitor (state-of-the-network overview): HTML page + JSON backend, with its
	// own background collectors for the census and the mine chain history
	monitor.Register(srv.addHandler, srv)
	// GET inactive UTXOs in LRB /get_inactive?[slots_back=<slot>]
	srv.addHandler(api.PathGetInactive, srv.getInactive)
	// Holders browser (capital per holder in the LRB): HTML page + JSON
	// endpoint, both off unless enabled by node configuration
	holders.Register(srv.addHandler, srv)
	oracledata.Register(srv.addHandler)
	// GET branch's back-chain for forward sync /get_branch_list?to_branch=<hex>&from_slot=<slot>
	srv.addHandler(api.PathGetBranchList, srv.getBranchList)
	// GET snapshot info /get_snapshot_info (slot, size, name)
	srv.addHandler(api.PathGetSnapshotInfo, srv.getSnapshotInfo)
	// GET snapshot file download /get_snapshot (binary, enable with snapshot.enable_download_api)
	srv.addHandler(api.PathGetSnapshot, srv.getSnapshot)

	// Transaction logger API
	// POST /api/v1/txlog/enable?level=<level>
	srv.addHandler(api.PathTxLogEnable, srv.txLogEnable)
	// GET /api/v1/txlog/get?prefix=<hex_prefix>&max=<max>
	srv.addHandler(api.PathTxLogGet, srv.txLogGet)
	// GET /api/v1/txlog/range?from=<unix_ns>&to=<unix_ns>&max=<max>
	srv.addHandler(api.PathTxLogRange, srv.txLogRange)
	// GET /api/v1/txlog/status
	srv.addHandler(api.PathTxLogStatus, srv.txLogStatus)

	// register handlers of tx API
	srv.registerTxAPIHandlers()
}

func (srv *server) getLedgerDefinition(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)
	srv.Tracef(TraceTag, "getLedgerDefinition invoked")

	// the library of the given slot, by default the active one
	lib := srv.activeLibrary()
	if slotParam := r.URL.Query().Get("slot"); slotParam != "" {
		slotVal, err := strconv.ParseUint(slotParam, 10, 32)
		if err != nil {
			api.WriteErr(w, "invalid slot parameter: must be non-negative 32-bit integer")
			return
		}
		lib = ledger.L(uint32(slotVal))
	}
	chainData := lib.UpgradeChainData()

	resp := api.LedgerDefinition{LedgerDefinitionJSON: txbuildercore.LedgerDefinitionJSON{
		UpgradeSlot:     chainData.UpgradeSlot,
		LibraryJSON:     string(lib.DefinitionsJSON()),
		LibraryHash:     hex.EncodeToString(chainData.LibraryHash[:]),
		PrevLibraryHash: hex.EncodeToString(chainData.PrevLibraryHash[:]),
		PrevUpgradeSlot: chainData.PrevUpgradeSlot,
		Commitment:      srv.libraryCommitment(chainData.UpgradeSlot),
	}}

	respBytes, err := json.Marshal(&resp)
	if err != nil {
		api.WriteErr(w, fmt.Sprintf("failed to marshal response: %v", err))
		return
	}
	if _, err = w.Write(respBytes); err != nil {
		srv.Log().Warnf("getLedgerDefinition: failed to write response: %v", err)
	}
}

// libraryCommitment is the proof that the baseline state of the latest reliable
// branch holds the upgrade UTXO of the slot: the branch bytes carry the baseline
// root in their stem output, the Merkle proof binds the UTXO to that root
// (kb/library_proof.md). Upgrade UTXOs are never consumed, so one branch proves
// every upgrade. The only gap is the slot right after an upgrade, when the UTXO
// is in the reliable branch's own state and not yet in a baseline.
func (srv *server) libraryCommitment(upgradeSlot uint32) *txbuildercore.LibraryCommitmentJSON {
	fail := func(format string, args ...any) *txbuildercore.LibraryCommitmentJSON {
		return &txbuildercore.LibraryCommitmentJSON{Error: fmt.Sprintf(format, args...)}
	}
	rdr, branchID, err := srv.reliableBaseline()
	if err != nil {
		return fail("%v", err)
	}
	oid := base.UpgradeOutputID(upgradeSlot)
	utxoBytes, found := rdr.GetUTXO(oid)
	if !found {
		return fail("upgrade commitment of slot %d is not yet in the baseline state of the latest reliable branch %s, retry in a slot",
			upgradeSlot, branchID.StringShort())
	}
	// read through the writer cache: a branch that has just become the latest
	// reliable one may not have reached the store yet
	txBytes := srv.GetTxBytes(&branchID)
	if len(txBytes) == 0 {
		return fail("transaction bytes of branch %s are not available", branchID.StringShort())
	}
	return (&txbuildercore.LibraryCommitment{
		BranchID:         branchID,
		BranchTxBytes:    txBytes,
		UpgradeUTXOBytes: utxoBytes,
		Proof:            rdr.UTXOProof(oid).Bytes(),
	}).JSONAble()
}

// reliableBaseline is the baseline state of the latest reliable branch: what a
// library commitment is proven against.
func (srv *server) reliableBaseline() (*multistate.Readable, base.TransactionID, error) {
	bd := srv.GetLatestReliableBranch()
	if bd == nil {
		return nil, base.TransactionID{}, fmt.Errorf("latest reliable branch has not been found")
	}
	branchID := bd.Stem.ID.TransactionID()
	dagDeltaData, ok := bd.Stem.Output.DAGDeltaData()
	if !ok {
		return nil, branchID, fmt.Errorf("branch %s carries no DAG delta data", branchID.StringShort())
	}
	root, err := common.VectorCommitmentFromBytes(ledger.CommitmentModel, dagDeltaData.BaselineRoot)
	if err != nil {
		return nil, branchID, fmt.Errorf("branch %s: baseline root: %v", branchID.StringShort(), err)
	}
	rdr, err := multistate.NewReadable(srv.StateStore(), root)
	if err != nil {
		return nil, branchID, fmt.Errorf("baseline state of branch %s is not available: %v", branchID.StringShort(), err)
	}
	return rdr, branchID, nil
}

// activeLibrary is the newest library whose upgrade UTXO the latest reliable
// branch's baseline holds: the newest one a wallet can be given with its proof. A
// library stored ahead of its activation slot, or activated a slot or two ago, is
// not served by default, so a wallet never meets a library it cannot verify and
// a long-running one switches when the served upgrade slot changes. A wallet
// naming a slot still gets that slot's library (kb/library_upgrade1.md).
func (srv *server) activeLibrary() *ledger.Library {
	lib := ledger.L(base.MaxSlot)
	for {
		chainData := lib.UpgradeChainData()
		if chainData.UpgradeSlot == 0 {
			return lib
		}
		if rdr, _, err := srv.reliableBaseline(); err == nil && rdr.HasUTXO(base.UpgradeOutputID(chainData.UpgradeSlot)) {
			return lib
		}
		lib = ledger.L(chainData.PrevUpgradeSlot)
	}
}

// getLedgerConstants returns the runtime ledger constants extracted
// from the library of the given slot, by default of the active library. The
// response body is the JSON-marshalled *txbuildercore.Constants;
// see kb/archive/shipped/wallet_eval_api.md.
func (srv *server) getLedgerConstants(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	lib := srv.activeLibrary()
	if slotParam := r.URL.Query().Get("slot"); slotParam != "" {
		slotVal, err := strconv.ParseUint(slotParam, 10, 32)
		if err != nil {
			api.WriteErr(w, "invalid slot parameter: must be non-negative 32-bit integer")
			return
		}
		lib = ledger.L(uint32(slotVal))
	}

	walletConsts := lib.Constants
	respBytes, err := json.Marshal(walletConsts)
	if err != nil {
		api.WriteErr(w, fmt.Sprintf("failed to marshal response: %v", err))
		return
	}
	_, _ = w.Write(respBytes)
}

// getLedgerTime returns the node's current ledger time. A wallet uses
// (slot, tick) directly as the transaction timestamp, avoiding a
// client-side wall-clock-to-ledger-time conversion.
func (srv *server) getLedgerTime(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	t := ledger.TimeNow()
	respBytes, err := json.Marshal(&api.LedgerTimeNow{
		Slot: t.Slot,
		Tick: t.Tick,
		Time: hex.EncodeToString(t.Bytes()),
	})
	if err != nil {
		api.WriteErr(w, fmt.Sprintf("failed to marshal response: %v", err))
		return
	}
	_, _ = w.Write(respBytes)
}

// maxSourceSize and maxSourceNesting bound EasyFL source compiled for an API
// caller. The compiler copies the rest of the source at every nesting level,
// so its time and memory grow with size times nesting; honest formulas are
// short and shallow.
const (
	maxSourceSize    = 16 * 1024
	maxSourceNesting = 64
	// an /eval request is also bounded by the number of its sources and the size of its results
	// together: a short formula can evaluate to 64 KiB
	maxEvalSources    = 1024
	maxEvalResultSize = 1024 * 1024
)

// checkSourceShape refuses source above the size or parenthesis nesting limit,
// before it reaches the compiler.
func checkSourceShape(src string) error {
	if len(src) > maxSourceSize {
		return fmt.Errorf("source size %d exceeds limit %d", len(src), maxSourceSize)
	}
	depth := 0
	for i := 0; i < len(src); i++ {
		switch src[i] {
		case '/':
			// the compiler drops a comment to the end of its line: parentheses in it nest nothing
			if strings.HasPrefix(src[i:], "//") {
				eol := strings.IndexByte(src[i:], '\n')
				if eol < 0 {
					return nil
				}
				i += eol
			}
		case '(':
			if depth++; depth > maxSourceNesting {
				return fmt.Errorf("source nesting exceeds limit %d", maxSourceNesting)
			}
		case ')':
			if depth--; depth < 0 {
				return fmt.Errorf("unbalanced parentheses")
			}
		}
	}
	return nil
}

// eval evaluates a batch of CLOSED EasyFL formulas against the library
// active at the requested slot (default MaxSlot). Per-formula failures
// (compile error, eval panic, type error) land in EvalResult.Error;
// the batch as a whole is HTTP 2xx as long as the request itself
// parses. See kb/archive/shipped/wallet_eval_api.md.
func (srv *server) eval(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxTxUploadSize)
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		api.WriteErr(w, fmt.Sprintf("read body: %v", err))
		return
	}
	var req api.EvalRequest
	if err = json.Unmarshal(bodyBytes, &req); err != nil {
		api.WriteErr(w, fmt.Sprintf("bad JSON: %v", err))
		return
	}

	slot := req.Slot
	if slot == 0 {
		slot = base.MaxSlot
	}
	lib := ledger.L(slot)

	// the batch as a whole stays within the per-source limit, so one request cannot multiply the
	// evaluation work by the number of sources it carries
	if len(req.Sources) > maxEvalSources {
		api.WriteErr(w, fmt.Sprintf("number of sources %d exceeds limit %d", len(req.Sources), maxEvalSources))
		return
	}
	totalSource := 0
	for _, src := range req.Sources {
		totalSource += len(src)
	}
	if totalSource > maxSourceSize {
		api.WriteErr(w, fmt.Sprintf("total source size %d exceeds limit %d", totalSource, maxSourceSize))
		return
	}

	results := make([]api.EvalResult, len(req.Sources))
	totalResult := 0
	for i, src := range req.Sources {
		if r.Context().Err() != nil {
			return
		}
		var bin []byte
		evalErr := util.CatchPanicOrError(func() error {
			if e := checkSourceShape(src); e != nil {
				return e
			}
			// a global data context makes the engine apply the library's evaluation rules (call
			// depth, call count and, from library upgrade 7, strict encoding); without it none apply
			b, e := lib.EvalFromSource(lib.Library.NewGlobalDataNoTrace(nil), src)
			if e != nil {
				return e
			}
			bin = b
			return nil
		})
		if evalErr != nil {
			results[i].Error = evalErr.Error()
			continue
		}
		if totalResult += len(bin); totalResult > maxEvalResultSize {
			api.WriteErr(w, fmt.Sprintf("total result size exceeds limit %d", maxEvalResultSize))
			return
		}
		results[i].Value = hex.EncodeToString(bin)
	}

	respBytes, err := json.Marshal(&api.EvalResponse{Results: results})
	if err != nil {
		api.WriteErr(w, fmt.Sprintf("failed to marshal response: %v", err))
		return
	}
	_, _ = w.Write(respBytes)
}

func (srv *server) getChainOutput(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	lst, ok := r.URL.Query()["chainid"]
	if !ok || len(lst) != 1 {
		api.WriteErr(w, "wrong parameters in request 'get_chain_output'")
		return
	}
	chainID, err := base.ChainIDFromHexString(lst[0])
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	resp := &api.ChainOutput{}
	err = srv.withLRB(func(rdr multistate.SugaredStateReader) error {
		o, err1 := rdr.GetChainOutputWithID(chainID)
		if err1 != nil {
			return err1
		}
		resp.ID = o.ID.StringHex()
		resp.Data = hex.EncodeToString(o.Output.Bytes())
		lrbid := rdr.GetStemOutput().ID.TransactionID()
		resp.LRBID = lrbid.StringHex()
		return nil
	})
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

// isKnownController answers whether the controller owns at least one output in
// the LRB state. It is the same predicate the transaction input queue applies to
// a sender: a transaction signed by a holder unknown in the LRB is dropped, so a
// wallet sending to a brand-new holder should warn that the target cannot spend
// until the transfer settles.
func (srv *server) isKnownController(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	lst, ok := r.URL.Query()["controller_id"]
	if !ok || len(lst) != 1 {
		api.WriteErr(w, "wrong parameters in request 'is_known_controller'")
		return
	}
	controllerID, err := hex.DecodeString(lst[0])
	if err != nil || len(controllerID) == 0 {
		api.WriteErr(w, "is_known_controller: 'controller_id' must be non-empty hex")
		return
	}

	resp := &api.KnownController{}
	err = srv.withLRB(func(rdr multistate.SugaredStateReader) error {
		resp.Known = rdr.IsKnownController(controllerID)
		lrbid := rdr.GetStemOutput().ID.TransactionID()
		resp.LRBID = lrbid.StringHex()
		return nil
	})
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getOutput(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	lst, ok := r.URL.Query()["id"]
	if !ok || len(lst) != 1 {
		api.WriteErr(w, "wrong parameter in request 'get_output'")
		return
	}
	oid, err := base.OutputIDFromHexString(lst[0])
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	resp := &api.OutputData{}
	err = srv.withLRB(func(rdr multistate.SugaredStateReader) error {
		oData, found := rdr.GetUTXO(oid)
		if !found {
			return errors.New(api.ErrGetOutputNotFound)
		}
		resp.OutputData = hex.EncodeToString(oData)
		lrbid := rdr.GetStemOutput().ID.TransactionID()
		resp.LRBID = lrbid.StringHex()
		return nil
	})
	if err != nil {
		api.WriteErr(w, api.ErrGetOutputNotFound)
		return
	}

	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

// maxTxUploadSize bounds the JSON request body. Sized to hold a tx
// plus up to 256 consumed_utxos at typical sizes plus JSON overhead.
const maxTxUploadSize = 2 * (1 << 20) // 2 MiB

// writeSubmitResp serialises a SubmitTxResponse onto w. Failures fall
// back to http.Error if JSON marshalling itself fails (should not
// happen for this fixed shape).
func writeSubmitResp(w http.ResponseWriter, resp api.SubmitTxResponse) {
	respBytes, err := json.Marshal(&resp)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(respBytes)
}

// writeSubmitErr writes a {ok:false, stage, error} response. Always
// HTTP 200 — the failure is reported in the JSON body, consistent
// with the rest of the API.
func writeSubmitErr(w http.ResponseWriter, stage, msg string) {
	writeSubmitResp(w, api.SubmitTxResponse{
		OK:    false,
		Stage: stage,
		Error: msg,
	})
}

// submitTx handles POST /api/v1/submit_tx. Body is a JSON
// SubmitTxRequest. Pipeline (fail-fast):
//
//  1. Parse + partial-context validate (always). On failure:
//     stage="parse".
//  2. Full-context validate (only if consumed_utxos non-empty and all
//     of them are in the LRB state with the supplied bytes; skipped if
//     any is not in the state). The loader is built positionally from
//     consumed_utxos[i] → tx.InputIDs[i]. On failure: stage="full".
//  3. Submit (only if validate_only != true). Calls the existing
//     async SubmitTxBytesFromAPI; success means enqueued. On
//     panic/error: stage="submit".
//
// Success → {ok:true, tx_id:"<hex>"}.
func (srv *server) submitTx(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, maxTxUploadSize)
	bodyBytes, err := io.ReadAll(r.Body)
	if err != nil {
		writeSubmitErr(w, api.SubmitStageParse, fmt.Sprintf("read body: %v", err))
		return
	}

	var req api.SubmitTxRequest
	if err = json.Unmarshal(bodyBytes, &req); err != nil {
		writeSubmitErr(w, api.SubmitStageParse, fmt.Sprintf("bad JSON: %v", err))
		return
	}

	txBytes, err := hex.DecodeString(req.TxBytes)
	if err != nil {
		writeSubmitErr(w, api.SubmitStageParse, fmt.Sprintf("tx_bytes hex: %v", err))
		return
	}

	// Stage 1: parse + partial-context validate.
	tx, err := transaction.ParseWithPartialValidation(txBytes)
	if err != nil {
		writeSubmitErr(w, api.SubmitStageParse, err.Error())
		return
	}

	// Stage 2: full-context validate (opt-in via consumed_utxos).
	if len(req.ConsumedUTXOs) > 0 {
		if len(req.ConsumedUTXOs) != tx.NumInputs() {
			writeSubmitErr(w, api.SubmitStageFull,
				fmt.Sprintf("consumed_utxos length %d does not match tx inputs %d",
					len(req.ConsumedUTXOs), tx.NumInputs()))
			return
		}
		decoded := make([][]byte, len(req.ConsumedUTXOs))
		for i, s := range req.ConsumedUTXOs {
			raw, decErr := hex.DecodeString(s)
			if decErr != nil {
				writeSubmitErr(w, api.SubmitStageFull,
					fmt.Sprintf("consumed_utxos[%d] hex: %v", i, decErr))
				return
			}
			decoded[i] = raw
		}
		inState, err := srv.consumedInLRB(tx, decoded)
		if err != nil {
			writeSubmitErr(w, api.SubmitStageFull, err.Error())
			return
		}
		// Full validation runs only on outputs the node itself holds. On
		// caller-supplied outputs it would let anyone make the node evaluate
		// arbitrary scripts against made-up funds, at no cost. An output not
		// yet in the LRB state (a chained wallet tx, a mine transit) skips
		// the stage; the workflow validates the tx anyway.
		if inState {
			loader := func(i byte) ([]byte, error) {
				if int(i) >= len(decoded) {
					return nil, fmt.Errorf("consumed_utxos[%d] missing", i)
				}
				return decoded[i], nil
			}
			if err = tx.SetFullContext(loader); err != nil {
				writeSubmitErr(w, api.SubmitStageFull, err.Error())
				return
			}
			if err = tx.ValidateFullContext(); err != nil {
				writeSubmitErr(w, api.SubmitStageFull, err.Error())
				return
			}
			// the node's policy checks too, or validate_only reports as valid what attachment refuses
			if err = tx.CheckNodePolicy(); err != nil {
				writeSubmitErr(w, api.SubmitStageFull, err.Error())
				return
			}
		}
	}

	// Stage 3: submit (async fire-and-forget) unless validate_only.
	if !req.ValidateOnly {
		err = util.CatchPanicOrError(func() error {
			srv.SubmitTxBytesFromAPI(slices.Clip(txBytes))
			return nil
		})
		if err != nil {
			srv.Tracef(TraceTag, "submit transaction: '%v'", err)
			writeSubmitErr(w, api.SubmitStageSubmit, err.Error())
			return
		}
	}

	txID := tx.ID()
	writeSubmitResp(w, api.SubmitTxResponse{
		OK:   true,
		TxID: txID.StringHex(),
	})
}

// consumedInLRB reports whether every consumed output of tx is in the LRB
// state with exactly the bytes the caller supplied. An output present with
// other bytes is an error: the caller's view of it is wrong.
func (srv *server) consumedInLRB(tx *transaction.Transaction, consumed [][]byte) (bool, error) {
	ret := true
	err := srv.withLRB(func(rdr multistate.SugaredStateReader) error {
		for i := range consumed {
			oid := tx.MustInputAt(byte(i))
			data, found := rdr.GetUTXO(oid)
			if !found {
				ret = false
				continue
			}
			if !bytes.Equal(data, consumed[i]) {
				return fmt.Errorf("consumed_utxos[%d] differs from output %s in the node's state", i, oid.StringShort())
			}
		}
		return nil
	})
	return ret, err
}

func (srv *server) getSyncInfo(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	syncInfo := srv.GetSyncInfo()
	respBin, err := json.MarshalIndent(syncInfo, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getPeersInfo(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	peersInfo := srv.GetPeersInfo()
	respBin, err := json.MarshalIndent(peersInfo, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getConnectivityMap(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	respBin, err := json.MarshalIndent(srv.GetConnectivityMap(), "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getConnectivityMatrix(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	respBin, err := json.MarshalIndent(srv.GetConnectivityMatrix(), "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getNodeInfo(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	nodeInfo := srv.GetNodeInfo()
	respBin, err := json.MarshalIndent(nodeInfo, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getMilestoneList(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	resp := api.KnownLatestMilestones{
		Sequencers: srv.GetKnownLatestMilestonesJSONAble(),
	}
	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

const (
	defaultMaxMainChainDepth = 20
	// maxLineageDepth bounds how many branches back a request may walk: each costs database reads
	maxLineageDepth = 1000
)

func (srv *server) getMainChain(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	var err error
	maxDepth := defaultMaxMainChainDepth
	lst, ok := r.URL.Query()["max"]
	if ok || len(lst) == 1 {
		if maxDepth, err = strconv.Atoi(lst[0]); err != nil {
			api.WriteErr(w, "wrong parameter 'max'")
			return
		}
	}
	maxDepth = min(max(maxDepth, 1), maxLineageDepth)
	main, err := multistate.GetMainChain(srv.StateStore(), maxDepth)
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	resp := api.MainChain{
		Branches: make([]api.BranchData, 0),
	}

	for _, br := range main {
		txid := br.Stem.ID.TransactionID()
		resp.Branches = append(resp.Branches, api.BranchData{
			ID:   txid.StringHex(),
			Data: *br.JSONAble(),
		})
	}

	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

// maxBranchListResponse bounds one get_branch_list response (DoS hygiene; the requestor controls the
// window via from_slot/to_branch, not a client-supplied count). The cap keeps the OLDEST entries
// (closest to from_slot), so a behind node always receives the branches it must commit next, and a
// fork-probe receives the window just above from_slot.
const maxBranchListResponse = 200

// maxBranchListSlots bounds the walk behind one get_branch_list response: the cap above keeps the
// oldest entries, so the source must walk all the way back to from_slot, at least one branch read per
// slot. A wider range is refused before anything is read. It equals the default forward-sync horizon
// (sync.max_slots_behind): a node further behind refuses to forward-sync anyway, while a node stuck
// far behind and asking for its old position every few seconds would cost a walk through the
// source's whole retained history each time.
const maxBranchListSlots = 8740

// getBranchList returns the back-chain (its own lineage) of a specific branch, oldest-first, used by
// the forward-sync module. The source walks back from to_branch itself, so the returned chain is
// guaranteed on to_branch's lineage. Fork detection is done by the requestor (it looks for one of its
// own committed branches in the returned list), so the server checks nothing about the requestor.
// See kb/sync_semantics.md.
//
// Parameters:
//   - to_branch=<hex txid> (required): the branch whose ancestry to return. Error if the source does
//     not know it (it is on a fork the source lacks) — the requestor then tries the next source.
//   - from_slot=<slot>: return branches with slot >= from_slot, i.e. down to and including the branch
//     at from_slot (the snapshot/genesis anchor when from_slot is its slot), so a node restored from a
//     snapshot can find its committed floor in the response. Refused when to_branch is more than
//     maxBranchListSlots after it.
func (srv *server) getBranchList(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	var fromSlot uint32
	if lst, ok := r.URL.Query()["from_slot"]; ok && len(lst) == 1 {
		v, err := strconv.Atoi(lst[0])
		if err != nil || v < 0 {
			api.WriteErr(w, "invalid 'from_slot' parameter")
			return
		}
		fromSlot = uint32(v)
	}

	lst, ok := r.URL.Query()["to_branch"]
	if !ok || len(lst) != 1 {
		api.WriteErr(w, "missing 'to_branch' parameter")
		return
	}
	toBranch, err := base.TransactionIDFromHexString(lst[0])
	if err != nil {
		api.WriteErr(w, "invalid 'to_branch' parameter")
		return
	}
	if toBranch.Slot() > fromSlot+maxBranchListSlots {
		api.WriteErr(w, fmt.Sprintf("range too long: to_branch is more than %d slots after from_slot; a node that far behind needs a fresher snapshot",
			maxBranchListSlots))
		return
	}
	if _, found := multistate.FetchRootRecord(srv.StateStore(), toBranch); !found {
		api.WriteErr(w, "to_branch not known to this source (different fork or not synced)")
		return
	}
	var collected []string
	multistate.IterateBranchIDsBack(srv.StateStore(), toBranch, func(branchID base.TransactionID) bool {
		if branchID.Slot() < fromSlot {
			return false
		}
		collected = append(collected, branchID.StringHex())
		// Include the from_slot boundary branch, then stop. This is what lets a node restored from the
		// genesis/snapshot find the common ancestor: its only committed branch is the snapshot anchor at
		// the lineage root, so it requests from_slot=<snapshot slot> and must see that branch in the
		// response (a fork probe matches it; the commit path filters it out as already-committed).
		// Stopping here also avoids walking below the snapshot anchor, which has no predecessor branch.
		if branchID.Slot() == fromSlot {
			return false
		}
		return true
	})

	// reverse to oldest-first order (closest to from_slot first) and cap, keeping the oldest entries
	n := len(collected)
	for i := 0; i < n/2; i++ {
		collected[i], collected[n-1-i] = collected[n-1-i], collected[i]
	}
	if len(collected) > maxBranchListResponse {
		collected = collected[:maxBranchListResponse]
	}
	resp := api.BranchList{
		Branches: collected,
		TopSlot:  toBranch.Slot(),
	}
	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getAllChains(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	var lst map[base.ChainID]multistate.ChainRecordInfo
	resp := api.Chains{
		Chains: make(map[string]api.OutputDataWithID),
	}

	err := srv.withLRB(func(rdr multistate.SugaredStateReader) error {
		var err1 error
		lst, err1 = rdr.GetAllChainsOld()
		lrbid := rdr.GetStemOutput().ID.TransactionID()
		resp.LRBID = lrbid.StringHex()
		return err1
	})
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	for chainID, ri := range lst {
		resp.Chains[chainID.StringHex()] = api.OutputDataWithID{
			ID:   ri.Output.ID.StringHex(),
			Data: hex.EncodeToString(ri.Output.Data),
		}
	}
	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getSequencers(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	resp := api.Sequencers{
		OutputData: make(map[string]api.SequencerData),
	}

	var err error

	err = srv.withLRB(func(rdr multistate.SugaredStateReader) error {
		var err1 error
		bySeq, err1 := rdr.GetSequencersWithDelegations()
		if err1 != nil {
			return err1
		}
		stem := rdr.GetStemOutput()
		lrbid := stem.ID.TransactionID()
		resp.LRBID = lrbid.StringHex()
		var uptime map[base.ChainID]uint32
		if lrb := srv.GetLatestReliableBranch(); lrb != nil && lrb.Stem.ID == stem.ID {
			resp.Supply = lrb.Supply
			seqIDs := make([]base.ChainID, 0, len(bySeq))
			for seqID := range bySeq {
				seqIDs = append(seqIDs, seqID)
			}
			uptime = uptimeCounter.Count(srv.StateStore(), lrb, seqIDs)
		}
		for seqID, seqData := range bySeq {
			sd := api.SequencerData{
				NumDelegations: len(seqData.Delegations),
				Uptime:         uptime[seqID],
			}
			if seqData.SequencerOutput != nil {
				sd.OutputDataWithID = api.OutputDataWithID{
					ID:   seqData.SequencerOutput.ID.StringHex(),
					Data: seqData.SequencerOutput.Output.Hex(),
				}
				sd.Bootstrap = api.ProducedByBootstrapTx(srv, seqData.SequencerOutput.ID)
			}
			resp.OutputData[seqID.StringHex()] = sd
		}
		return nil
	})
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getLatestReliableBranch(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	bd := srv.GetLatestReliableBranch()
	if bd == nil {
		api.WriteErr(w, "latest reliable branch (LRB) has not been found")
		return
	}

	resp := &api.LatestReliableBranch{
		BranchData: *bd.JSONAble(),
		BranchID:   bd.Stem.ID.TransactionID(),
	}
	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getEarliestBranchIDs(w http.ResponseWriter, _ *http.Request) {
	api.SetHeader(w)

	resp := &api.EarliestBranchIDs{}
	for _, id := range srv.GetEarliestBranchIDs() {
		resp.IDs = append(resp.IDs, id.StringHex())
	}
	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

const maxReturnInactive = 1000

func (srv *server) getInactive(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	var slotsBack uint32
	if lst, ok := r.URL.Query()["slots_back"]; ok {
		// one unsigned 32-bit value: a signed parse would let negative values wrap around
		if len(lst) != 1 {
			api.WriteErr(w, "slots_back must be given once")
			return
		}
		n, err := strconv.ParseUint(lst[0], 10, 32)
		if err != nil {
			api.WriteErr(w, err.Error())
			return
		}
		slotsBack = uint32(n)
	} else {
		slotsBack = 360 // one hour by default
	}

	resp := api.InactiveUTXOs{
		UTXOs: make([]api.UTXOWithLock, 0),
	}

	var err, err1 error
	var since uint32
	var outs []ledger.OutputWithID

	err = srv.withLRB(func(rdr multistate.SugaredStateReader) error {
		lrbid := rdr.GetStemOutput().ID.TransactionID()
		resp.LRBID = lrbid.StringHex()
		if lrbid.Slot() > slotsBack {
			since = lrbid.Slot() - slotsBack
		}
		resp.SinceSlot = since
		// TODO incorrect if more than max. Reimplement
		outs, err1 = rdr.ScanInactive(lrbid.Slot(), since, maxReturnInactive)
		if err1 != nil {
			return err1
		}
		return nil
	})
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	for _, o := range outs {
		resp.UTXOs = append(resp.UTXOs, api.UTXOWithLock{
			ID:           o.ID.StringHex(),
			Lock:         o.Output.Lock().String(),
			Amount:       o.Output.TokenBalance(),
			OutputString: o.String(),
		})
	}

	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) checkTxIDIncludedInLRB(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	var txid base.TransactionID
	var err error

	// mandatory parameter txid
	lst, ok := r.URL.Query()["txid"]
	if !ok || len(lst) != 1 {
		api.WriteErr(w, "txid expected")
		return
	}
	txid, err = base.TransactionIDFromHexString(lst[0])
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	maxDepth := 1 // default max depth is 1
	// optional parameter
	lst, ok = r.URL.Query()["max_depth"]
	if ok && len(lst) == 1 {
		maxDepth, err = strconv.Atoi(lst[0])
		if err != nil {
			api.WriteErr(w, err.Error())
			return
		}
		if maxDepth < 0 {
			// wrong value reset to default
			maxDepth = 1
		}
		maxDepth = min(maxDepth, maxLineageDepth)
	}

	lrbid, foundAtDepth := srv.CheckTransactionInLRB(txid, maxDepth)
	resp := api.CheckTxIDInLRB{
		TxID:         txid.StringHex(),
		LRBID:        lrbid.StringHex(),
		FoundAtDepth: foundAtDepth,
	}

	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

func (srv *server) getSequencerTargetInfo(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	lst, ok := r.URL.Query()["chainid"]
	if !ok || len(lst) != 1 {
		api.WriteErr(w, "wrong parameters in request 'get_sequencer_target_info': expected ?chainid=<hex>")
		return
	}
	seqID, err := base.ChainIDFromHexString(lst[0])
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	resp := &api.SequencerTargetInfo{}
	err = srv.withLRB(func(rdr multistate.SugaredStateReader) error {
		o, err1 := rdr.GetChainOutputWithID(seqID)
		if err1 != nil {
			return err1
		}
		if !o.Output.IsSequencerOutput() {
			return fmt.Errorf("chain %s is not a sequencer", seqID.StringShort())
		}
		seqData, ok := o.Output.SequencerOutputData()
		if !ok {
			return fmt.Errorf("cannot parse sequencer output data for %s", seqID.StringShort())
		}

		nowSlot := ledger.SlotNow()
		lib := ledger.L(nowSlot)
		cc := seqData.ChainConstraint

		resp.SequencerID = seqID.String()
		resp.OriginSlot = cc.OriginSlot
		resp.CurrentOutputSlot = o.ID.Slot()
		resp.TransitionCounter = cc.TransitionCounter
		resp.BranchCounter = cc.BranchCounter

		if seqData.SequencerData != nil {
			sd := seqData.SequencerData
			resp.Name = sd.Name()
			resp.MinimumFee = sd.MinimumFee()
			resp.ProfitMarginPml = sd.InflationProfitMarginPromille()
			resp.Greedy = sd.IsGreedy()
			resp.Pace = sd.Pace()
			resp.EnforceFreezeBounds = sd.IsFreezeBoundsEnforced()
			if bound, limited := sd.MaxFrozenCoverage(); limited {
				resp.MaxFrozen = &bound
			}
			resp.MaxFrozenDelegations = sd.MaxFrozenDelegations
		}

		resp.TokenBalance = o.Output.TokenBalance()
		resp.StorageDeposit = ledger.MinimumStorageDeposit(o.Output)
		// Epoch params come from this sequencer chain's sequencer constraint
		// (which is what makes it a sequencer chain in the first place), so a
		// missing or unparseable constraint here means the output is not what
		// the caller asked about — there is no meaningful value to fall back to.
		seqBytes, err := o.Output.At(int(ledger.SequencerConstraintFixedIndex))
		if err != nil || len(seqBytes) == 0 {
			return fmt.Errorf("chain %s is not a sequencer chain", seqID.StringShort())
		}
		seq, err := ledger.SequencerConstraintFromBytesWithLib(seqBytes, lib)
		if err != nil {
			return fmt.Errorf("cannot parse sequencer constraint of %s: %w", seqID.StringShort(), err)
		}
		epochSlots := lib.DelegationEpochSlots
		maxFrozenEpochs := byte(lib.DelegationMaxFrozenEpochs)
		resp.CoverageDelta = seq.CoverageDelta
		resp.FrozenCoverage = o.Output.Amounts().FrozenCoverageVector(maxFrozenEpochs)
		resp.CumulativeChainInflation = cc.CumulativeChainInflation
		resp.CumulativeBranchBonus = cc.CumulativeBranchBonus

		resp.NowSlot = nowSlot
		resp.CurrentEpoch = lib.EpochFromSlotDirect(seqID, nowSlot, epochSlots)
		resp.NextEpochBoundarySlot = lib.LastSlotInEpochDirect(seqID, resp.CurrentEpoch, epochSlots)
		resp.MaxFrozenEpochs = uint32(maxFrozenEpochs)
		resp.EpochDurationSlots = epochSlots
		resp.CoverageUpperBound = lib.CoverageContributionUpperBound(nowSlot)

		lrbid := rdr.GetStemOutput().ID.TransactionID()
		resp.LRBID = lrbid.StringHex()
		return nil
	})
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}

	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

// getOutputs is the unified state-query endpoint described in
// kb/archive/shipped/get_outputs.md. Single mandatory parameter `index_value`
// (1..255 byte hex), optional sort/filter/limit parameters. Response
// is api.GetOutputsResponse.
func (srv *server) getOutputs(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	writeErr := func(msg string) {
		respBin, err := json.MarshalIndent(&api.GetOutputsResponse{
			Error: api.Error{Error: msg},
		}, "", "  ")
		util.AssertNoError(err)
		_, _ = w.Write(respBin)
	}

	q := r.URL.Query()

	indexValueLst, ok := q["index_value"]
	if !ok || len(indexValueLst) != 1 || indexValueLst[0] == "" {
		writeErr("get_outputs: missing required parameter 'index_value'")
		return
	}
	indexValue, err := hex.DecodeString(indexValueLst[0])
	if err != nil {
		writeErr(fmt.Sprintf("get_outputs: invalid hex in 'index_value': %v", err))
		return
	}
	if len(indexValue) < 1 || len(indexValue) > 255 {
		writeErr(fmt.Sprintf("get_outputs: 'index_value' must be 1..255 bytes, got %d", len(indexValue)))
		return
	}

	maxOutputs := api.GetOutputsDefaultMaxOutputs
	if v, ok := q["max_outputs"]; ok && len(v) == 1 && v[0] != "" {
		n, err := strconv.Atoi(v[0])
		if err != nil || n <= 0 {
			writeErr(fmt.Sprintf("get_outputs: invalid 'max_outputs': %s", v[0]))
			return
		}
		maxOutputs = n
	}

	sortBy := api.GetOutputsSortByTimestamp
	if v, ok := q["sort_by"]; ok && len(v) == 1 {
		switch v[0] {
		case api.GetOutputsSortByTimestamp, api.GetOutputsSortByAmount:
			sortBy = v[0]
		default:
			writeErr(fmt.Sprintf("get_outputs: invalid 'sort_by': %s", v[0]))
			return
		}
	}

	sortOrder := api.GetOutputsSortOrderAsc
	if v, ok := q["sort_order"]; ok && len(v) == 1 {
		switch v[0] {
		case api.GetOutputsSortOrderAsc, api.GetOutputsSortOrderDesc:
			sortOrder = v[0]
		default:
			writeErr(fmt.Sprintf("get_outputs: invalid 'sort_order': %s", v[0]))
			return
		}
	}

	var forAmount uint64
	if v, ok := q["for_amount"]; ok && len(v) == 1 && v[0] != "" && v[0] != "none" {
		n, err := strconv.ParseUint(v[0], 10, 64)
		if err != nil {
			writeErr(fmt.Sprintf("get_outputs: invalid 'for_amount': %s", v[0]))
			return
		}
		forAmount = n
	}

	lockType := api.GetOutputsLockTypeSigLock
	if v, ok := q["lock_type"]; ok && len(v) == 1 {
		switch v[0] {
		case api.GetOutputsLockTypeAll,
			api.GetOutputsLockTypeSigLock,
			api.GetOutputsLockTypeChainLock,
			api.GetOutputsLockTypeTagAlongMaster,
			api.GetOutputsLockTypeTagAlongTarget,
			api.GetOutputsLockTypeDelegateMaster,
			api.GetOutputsLockTypeDelegateTarget:
			lockType = v[0]
		default:
			writeErr(fmt.Sprintf("get_outputs: invalid 'lock_type': %s", v[0]))
			return
		}
	}

	// tri-state: nil = no filter (both chained and non-chained);
	// &true = only chained; &false = only non-chained.
	var chainedFilter *bool
	if v, ok := q["chained"]; ok && len(v) == 1 && v[0] != "" {
		switch v[0] {
		case "true":
			t := true
			chainedFilter = &t
		case "false":
			f := false
			chainedFilter = &f
		default:
			writeErr(fmt.Sprintf("get_outputs: invalid 'chained': %s", v[0]))
			return
		}
	}

	// spendable=true post-filters the result set to outputs claimable
	// by the given indexValue (treated as the wallet's holder ID)
	// under a SINGLE-input signature unlock at target_slot. The slot
	// is needed for the sendWithDeadline Δ check (accept-window vs
	// reclaim-window). See kb/archive/shipped/wallet_eval_api.md (Phase C3').
	spendableFilter := false
	if v, ok := q["spendable"]; ok && len(v) == 1 {
		switch v[0] {
		case "true":
			spendableFilter = true
		case "false", "":
			// default
		default:
			writeErr(fmt.Sprintf("get_outputs: invalid 'spendable': %s", v[0]))
			return
		}
	}

	// target_slot is the slot the caller intends to use as the tx
	// timestamp slot — sendWithDeadline Δ is measured against it.
	// 0 / omitted → default to the server's current LRB slot.
	var targetSlot uint32
	if v, ok := q["target_slot"]; ok && len(v) == 1 && v[0] != "" {
		n, err := strconv.ParseUint(v[0], 10, 32)
		if err != nil {
			writeErr(fmt.Sprintf("get_outputs: invalid 'target_slot': %s", v[0]))
			return
		}
		targetSlot = uint32(n)
	}

	// lrb_depth selects WHICH state snapshot to read: 0 (default) is the
	// LRB itself, N is the branch N back along its lineage. Reading a
	// branch or two back trades one slot of visibility for a more settled
	// view. Independent of target_slot, which is when the caller's tx will
	// land and what the Δ window checks are measured against.
	var lrbDepth int
	if v, ok := q["lrb_depth"]; ok && len(v) == 1 && v[0] != "" {
		n, err := strconv.Atoi(v[0])
		if err != nil || n < 0 || n > maxLineageDepth {
			writeErr(fmt.Sprintf("get_outputs: 'lrb_depth' must be 0..%d, got %s", maxLineageDepth, v[0]))
			return
		}
		lrbDepth = n
	}

	resp := &api.GetOutputsResponse{LRBDepth: lrbDepth}

	err = srv.withLRBAtDepth(lrbDepth, func(rdr multistate.SugaredStateReader) error {
		lrbid := rdr.GetStemOutput().ID.TransactionID()
		resp.LRBID = lrbid.StringHex()

		// Step 1: trie iteration with cap. Collect raw {oid, odata}.
		type rawHit struct {
			oid   base.OutputID
			odata []byte
		}
		hits := make([]rawHit, 0, 64)
		err1 := rdr.IterateUTXOsForController(indexValue, func(oid base.OutputID, odata []byte) bool {
			if len(hits) >= api.GetOutputsIterationCap {
				resp.LimitExceeded = true
				return false
			}
			hits = append(hits, rawHit{oid: oid, odata: odata})
			return true
		})
		if err1 != nil {
			return err1
		}

		// Step 2: hydrate to *Output (lib-free structural parse).
		type parsedHit struct {
			oid    base.OutputID
			out    *ledger.Output
			amount uint64
		}
		parsed := make([]parsedHit, 0, len(hits))
		for _, h := range hits {
			o, err := ledger.OutputFromBytes(h.odata)
			if err != nil {
				return fmt.Errorf("get_outputs: parse output %s: %w", h.oid.String(), err)
			}
			parsed = append(parsed, parsedHit{oid: h.oid, out: o, amount: o.TokenBalance()})
		}

		// Step 3 + 4: filter by lock_type + role and by chained.
		filtered := parsed[:0]
		for _, p := range parsed {
			if !matchesLockType(p.out, indexValue, lockType) {
				continue
			}
			if chainedFilter != nil {
				isChained := p.out.ChainConstraint() != nil
				if *chainedFilter != isChained {
					continue
				}
			}
			filtered = append(filtered, p)
		}

		// Step 4b: spendable filter (sigLock owned + claim-eligible
		// sendWithDeadline at target_slot, defaulting to LRB slot).
		// Lock dispatch uses the library active at that same slot.
		// See kb/archive/shipped/wallet_eval_api.md.
		if spendableFilter {
			slot := targetSlot
			if slot == 0 {
				slot = lrbid.Timestamp().Slot
			}
			lib := ledger.L(slot)
			kept := filtered[:0]
			for _, p := range filtered {
				if isSpendableForAccount(p.out, p.oid, indexValue, slot, lib) {
					kept = append(kept, p)
				}
			}
			filtered = kept
		}

		// Step 5: sort.
		sortDesc := sortOrder == api.GetOutputsSortOrderDesc
		sort.SliceStable(filtered, func(i, j int) bool {
			var less bool
			switch sortBy {
			case api.GetOutputsSortByAmount:
				less = filtered[i].amount < filtered[j].amount
			default: // timestamp — by ledger time of OutputID
				ti := filtered[i].oid.Timestamp()
				tj := filtered[j].oid.Timestamp()
				if ti == tj {
					less = bytes.Compare(filtered[i].oid[:], filtered[j].oid[:]) < 0
				} else {
					less = ti.Before(tj)
				}
			}
			if sortDesc {
				return !less
			}
			return less
		})

		// Step 6: AvailableAmount over the (possibly capped) filtered set.
		var avail uint64
		for _, p := range filtered {
			avail += p.amount
		}
		resp.AvailableAmount = avail

		// Step 7: for_amount prefix. for_amount == 0 means unset.
		out := filtered
		if forAmount > 0 {
			var sum uint64
			cut := len(filtered)
			for i, p := range filtered {
				sum += p.amount
				if sum >= forAmount {
					cut = i + 1
					break
				}
			}
			// If unreachable (avail < forAmount), keep the full set;
			// the caller detects shortfall from AvailableAmount.
			if sum >= forAmount {
				out = filtered[:cut]
			}
		}

		// Step 8: truncate to max_outputs.
		if len(out) > maxOutputs {
			out = out[:maxOutputs]
		}

		resp.Outputs = make([]api.OutputDataWithID, 0, len(out))
		for _, p := range out {
			resp.Outputs = append(resp.Outputs, api.OutputDataWithID{
				ID:   p.oid.StringHex(),
				Data: p.out.Hex(),
			})
		}
		return nil
	})
	if err != nil {
		writeErr(err.Error())
		return
	}

	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		writeErr(err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

// matchesLockType returns true iff the output's lock kind and the role
// the indexValue plays inside it match the requested filter.
func matchesLockType(o *ledger.Output, indexValue []byte, lockType string) bool {
	if lockType == api.GetOutputsLockTypeAll {
		return true
	}
	values := o.IndexValues()
	name := o.Lock().Name()
	switch lockType {
	case api.GetOutputsLockTypeSigLock:
		return name == ledger.SigLockName && len(values) > 0 && bytes.Equal(values[0], indexValue)
	case api.GetOutputsLockTypeChainLock:
		return name == ledger.ChainLockName && len(values) > 0 && bytes.Equal(values[0], indexValue)
	case api.GetOutputsLockTypeTagAlongMaster:
		return name == ledger.TagAlongLockName && len(values) > 0 && bytes.Equal(values[0], indexValue)
	case api.GetOutputsLockTypeTagAlongTarget:
		return name == ledger.TagAlongLockName && len(values) > 1 && bytes.Equal(values[1], indexValue)
	case api.GetOutputsLockTypeDelegateMaster:
		return name == ledger.DelegateLockName && len(values) > 0 && bytes.Equal(values[0], indexValue)
	case api.GetOutputsLockTypeDelegateTarget:
		return name == ledger.DelegateLockName && len(values) > 1 && bytes.Equal(values[1], indexValue)
	}
	return false
}

// isSpendableForAccount returns true iff accountHID has a recognised
// single-signature claim on the output at targetSlot. It delegates to the
// shared txbuildercore.ClassifySpendable so the node and the wallet agree
// on what's claimable; any class other than SpendNotForAccount means the
// account has a claim (the fine-grained simple / needs-return-receipt /
// unknown-structure distinction is left to the caller — e.g. `proxi node
// compact` consumes only the simple ones and surfaces the rest).
//
// Recognised claims: a sigLock(accountHID) output; a sendWithDeadline output
// where accountHID is master in the reclaim window (Δ ≥ acceptanceSlots) or
// the sigLock target in the acceptance window (Δ < acceptanceSlots); a
// tagAlong output where accountHID is the sender and the target sequencer's
// window has closed (Δ ≥ constTagAlongSlots). chainLock-target acceptance and
// the tagAlong target side are excluded (both need the chain input). `lib`
// (the library at targetSlot) is the bytecode parser and the source of the
// tag-along window, which is a ledger constant rather than a lock argument.
func isSpendableForAccount(o *ledger.Output, oid base.OutputID, accountHID []byte, targetSlot uint32, lib *ledger.Library) bool {
	var hid base.HolderID
	if len(accountHID) != len(hid) {
		return false
	}
	copy(hid[:], accountHID)
	cls, err := txbuildercore.ClassifySpendable(lib, o.Bytes(), oid.Slot(), hid, targetSlot, lib.TagAlongSlots)
	if err != nil {
		return false
	}
	return cls != txbuildercore.SpendNotForAccount
}

func (srv *server) withLRB(fun func(rdr multistate.SugaredStateReader) error) error {
	return util.CatchPanicOrError(func() error {
		rdr, err1 := srv.LatestReliableState()
		if err1 != nil {
			return err1
		}
		return fun(rdr)
	})
}

// withLRBAtDepth runs fun against the state of the branch `depth` branches back
// from the LRB along its own lineage. depth 0 is the LRB itself. The lineage is
// walked by stem predecessor, so the branch reached is the one the LRB actually
// builds on, not merely some branch of that slot. Fails rather than falling back
// to a shallower branch when the chain is shorter than requested (pruned state,
// a node just restored from a snapshot), so a caller asking for settled state
// never silently gets the tip.
func (srv *server) withLRBAtDepth(depth int, fun func(rdr multistate.SugaredStateReader) error) error {
	if depth <= 0 {
		return srv.withLRB(fun)
	}
	return util.CatchPanicOrError(func() error {
		lrb := srv.GetLatestReliableBranch()
		if lrb == nil {
			return fmt.Errorf("withLRBAtDepth: can't find latest reliable branch")
		}
		var target *multistate.BranchData
		// walked counts steps actually taken back from the LRB, so it is
		// incremented on arrival at a branch rather than on the intent to
		// look for one: a chain that ends early must leave walked short of
		// depth, or the guard below would accept a shallower branch.
		walked := -1
		multistate.IterateBranchChainBack(srv.StateStore(), lrb, func(_ *base.TransactionID, bd *multistate.BranchData) bool {
			target = bd
			walked++
			return walked < depth
		})
		if walked < depth {
			return fmt.Errorf("withLRBAtDepth: only %d branch(es) available back from the LRB, %d requested", walked, depth)
		}
		rdr, err := multistate.NewSugaredReadableState(srv.StateStore(), target.Root)
		if err != nil {
			return fmt.Errorf("withLRBAtDepth: %w", err)
		}
		return fun(rdr)
	})
}

func Run(addr string, env environment, mux *http.ServeMux) {
	srv := &server{
		Server: &http.Server{
			Addr:         addr,
			ReadTimeout:  10 * time.Second,
			WriteTimeout: 10 * time.Second,
			IdleTimeout:  10 * time.Second,
			// serve the caller-provided private mux, never http.DefaultServeMux
			Handler: mux,
		},
		environment: env,
		mux:         mux,
	}
	srv.registerHandlers()
	srv.registerMetrics()

	// Graceful shutdown: on stop, refuse new connections and let running requests finish.
	// The server is a work process stopped only after that, because the databases close once
	// all work processes have stopped: a request still running then reads a closed database
	// and panics. A request running past the shutdown timeout can still meet it.
	const workProcessName = "api_server"
	env.MarkWorkProcessStarted(workProcessName)
	go func() {
		<-env.Ctx().Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		env.MarkWorkProcessStopped(workProcessName)
	}()

	err := srv.ListenAndServe()
	if err != nil && err != http.ErrServerClosed {
		env.Log().Errorf("API server error: %v", err)
	}
}

func (srv *server) registerMetrics() {
	srv.metrics.totalRequests = prometheus.NewCounter(prometheus.CounterOpts{
		Name: "proxima_api_totalRequests",
		Help: "total API requests",
	})
	srv.MetricsRegistry().MustRegister(srv.metrics.totalRequests)
}

// SubscribeMiningTx relays fair-launch mine-chain transits to a subscriber as
// raw bytes. It adapts the workflow event so consumers (the monitor) need not
// depend on core/workflow. The transit is not constraint-validated at this
// point — its proof of work is unverified and the shape marking it a mine
// transit is forgeable, so a subscriber counting transits must check the
// mine-chain rules itself.
func (srv *server) SubscribeMiningTx(fun func(txid base.TransactionID, txBytes []byte) bool) {
	srv.environment.OnNewMiningTx(func(data *workflow.NewMiningTxEventData) bool {
		return fun(data.TxID, data.TxBytes)
	})
}

func (srv *server) addHandler(pattern string, handler func(http.ResponseWriter, *http.Request)) {
	srv.mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		srv.Tracef(TraceTag, "API request: %s from %s", r.URL.String(), r.RemoteAddr)
		handler(w, r)
		srv.metrics.totalRequests.Inc()
	})
}

// Bounds on one get_cleanable_outputs scan. The chunk budget keeps a single
// request's trie work bounded when the tail of the state is long and clean;
// the caller resumes from NextChunk.
const (
	cleanableDefaultMaxOutputs = 5
	cleanableMaxOutputs        = 64
	cleanableMaxChunksPerScan  = 256
)

// tallyCleanable adds one cleanable output to the per-lock-kind aggregate.
// Keying by lock symbol rather than by a fixed enum means a conditional lock
// added later shows up in the report without touching this code.
func tallyCleanable(tally map[string]api.CleanableTally, oData []byte) {
	o, err := ledger.OutputFromBytes(oData)
	if err != nil {
		return
	}
	name := o.Lock().Name()
	t := tally[name]
	t.Count++
	t.Amount += o.TokenBalance()
	tally[name] = t
}

// getCleanableOutputs scans old state for dust that has fallen into the public
// window of its conditional lock, where any signer may consume it.
//
// The scan walks slot CHUNKS downward (256 slots per trie traversal — see
// multistate.SlotChunk) starting at from_chunk, and cuts as soon as
// max_outputs have been collected, so a caller taking small bites pays for
// little more than it reads. Without from_chunk it starts at the newest chunk
// that can possibly hold public dust: nothing younger than the shortest public
// deadline (the tag-along reclaim window) qualifies under any lock.
//
// GET '/api/v1/get_cleanable_outputs?[from_chunk=N][&max_outputs=M]'
func (srv *server) getCleanableOutputs(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	writeErr := func(msg string) {
		respBin, err := json.MarshalIndent(&api.GetCleanableOutputsResponse{
			Error: api.Error{Error: msg},
		}, "", "  ")
		util.AssertNoError(err)
		_, _ = w.Write(respBin)
	}

	q := r.URL.Query()

	maxOutputs := cleanableDefaultMaxOutputs
	if v, ok := q["max_outputs"]; ok && len(v) == 1 && v[0] != "" {
		n, err := strconv.Atoi(v[0])
		if err != nil || n <= 0 || n > cleanableMaxOutputs {
			writeErr(fmt.Sprintf("get_cleanable_outputs: 'max_outputs' must be 1..%d, got %s", cleanableMaxOutputs, v[0]))
			return
		}
		maxOutputs = n
	}

	var fromChunk uint32
	fromChunkGiven := false
	if v, ok := q["from_chunk"]; ok && len(v) == 1 && v[0] != "" {
		n, err := strconv.ParseUint(v[0], 10, 32)
		if err != nil {
			writeErr(fmt.Sprintf("get_cleanable_outputs: invalid 'from_chunk': %s", v[0]))
			return
		}
		fromChunk, fromChunkGiven = uint32(n), true
	}

	// count_only tallies instead of returning outputs. It exists because the
	// scan has no within-chunk cursor: a caller that only reads would get the
	// same first max_outputs back on every call and could never total the
	// dust. A cleaner makes progress by consuming what it was given; a report
	// has to be able to count without consuming.
	countOnly := false
	if v, ok := q["count_only"]; ok && len(v) == 1 {
		switch v[0] {
		case "true":
			countOnly = true
		case "false", "":
		default:
			writeErr(fmt.Sprintf("get_cleanable_outputs: invalid 'count_only': %s", v[0]))
			return
		}
	}

	resp := &api.GetCleanableOutputsResponse{CountOnly: countOnly}
	if countOnly {
		resp.Tally = make(map[string]api.CleanableTally)
	}
	err := srv.withLRB(func(rdr multistate.SugaredStateReader) error {
		stemID := rdr.GetStemOutput().ID.TransactionID()
		resp.LRBID = stemID.StringHex()
		targetSlot := stemID.Slot()

		lib := ledger.L(targetSlot)
		// Nothing younger than the shortest public deadline can qualify, so
		// that is where an unanchored scan starts.
		if !fromChunkGiven {
			if targetSlot < lib.TagAlongReclaimSlots {
				resp.Exhausted = true
				return nil
			}
			fromChunk = multistate.SlotChunk(targetSlot - lib.TagAlongReclaimSlots)
		}

		chunk := fromChunk
		for scanned := 0; scanned < cleanableMaxChunksPerScan; scanned++ {
			cut := false
			err := rdr.IterateUTXOsInSlotChunk(chunk, func(oid base.OutputID, oData []byte) bool {
				cls, err := txbuildercore.ClassifyCleanable(lib, oData, oid.Slot(), targetSlot, lib.TagAlongReclaimSlots)
				if err != nil {
					return true
				}
				switch cls {
				case txbuildercore.CleanSimple:
					if countOnly {
						tallyCleanable(resp.Tally, oData)
						break
					}
					resp.Outputs = append(resp.Outputs, api.OutputDataWithID{
						ID:   oid.StringHex(),
						Data: hex.EncodeToString(oData),
					})
				case txbuildercore.CleanNeedsReturn:
					resp.NeedsReturn++
				}
				// A tally walks its whole chunk budget: it is bounded by
				// chunks, not by how much dust it finds.
				cut = !countOnly && len(resp.Outputs) >= maxOutputs
				return !cut
			})
			if err != nil {
				return err
			}
			if cut {
				// Cut mid-chunk: this chunk may still hold dust, so resume here.
				resp.NextChunk = chunk
				return nil
			}
			if chunk == 0 {
				resp.Exhausted = true
				resp.NextChunk = 0
				return nil
			}
			chunk--
		}
		resp.NextChunk = chunk
		return nil
	})
	if err != nil {
		writeErr(err.Error())
		return
	}
	respBin, err := json.MarshalIndent(resp, "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	srv.writeResponse(w, respBin)
}

package server

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/oracle"
)

// prefixCacheTTL is how long a resolved sequencer prefix is kept after it was last used.
const prefixCacheTTL = 24 * time.Hour

type (
	// prefixCache maps the 8-byte sequencer prefixes of oracle data to full chain IDs. It is fed
	// from the latest reliable state whenever an unknown prefix arrives, and keeps what it learned
	// from earlier states, so a sequencer that has since left the state still resolves.
	prefixCache struct {
		mutex     sync.Mutex
		m         map[oracle.Prefix]prefixCacheEntry
		lastPurge time.Time
	}

	prefixCacheEntry struct {
		chainID  base.ChainID
		lastUsed time.Time
	}
)

func (c *prefixCache) resolve(prefix oracle.Prefix, rdr multistate.SugaredStateReader) (base.ChainID, error) {
	c.mutex.Lock()
	defer c.mutex.Unlock()

	now := time.Now()
	if c.m == nil {
		c.m = make(map[oracle.Prefix]prefixCacheEntry)
	}
	if now.Sub(c.lastPurge) > time.Hour {
		for p, e := range c.m {
			if now.Sub(e.lastUsed) > prefixCacheTTL {
				delete(c.m, p)
			}
		}
		c.lastPurge = now
	}
	if e, ok := c.m[prefix]; ok {
		e.lastUsed = now
		c.m[prefix] = e
		return e.chainID, nil
	}
	// The outputs are read after the iteration: it holds the state reader's lock, which reading an
	// output takes again, and the reader is shared with the attacher and the sequencer.
	tips := make(map[base.ChainID]base.OutputID)
	err := rdr.IterateChainTipsWithPrefix(prefix[:], func(chainID base.ChainID, oid base.OutputID) bool {
		tips[chainID] = oid
		return true
	})
	if err != nil {
		return base.ChainID{}, err
	}
	// a prefix shared by two sequencer chains of the state cannot be told apart here
	var found []base.ChainID
	for chainID, oid := range tips {
		if o := rdr.GetOutput(oid); o != nil && o.IsSequencerOutput() {
			found = append(found, chainID)
		}
	}
	if len(found) != 1 {
		return base.ChainID{}, fmt.Errorf("prefix %s matches %d sequencer chains", hex.EncodeToString(prefix[:]), len(found))
	}
	c.m[prefix] = prefixCacheEntry{chainID: found[0], lastUsed: now}
	return found[0], nil
}

var oraclePrefixes prefixCache

// GET request format: '/api/v1/get_oracle_data?[branch=<hex txid>][&back=1]': the oracle data of the
// branch, or of the latest reliable branch without it; back=1 takes the previous branch on its lineage.
func (srv *server) getOracleData(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	var bd *multistate.BranchData
	if lst, ok := r.URL.Query()["branch"]; ok && len(lst) == 1 {
		branchID, err := base.TransactionIDFromHexString(lst[0])
		if err != nil {
			api.WriteErr(w, err.Error())
			return
		}
		if bd = srv.findBranch(branchID); bd == nil {
			api.WriteErr(w, fmt.Sprintf("branch %s not found", branchID.StringShort()))
			return
		}
	} else if bd = srv.GetLatestReliableBranch(); bd == nil {
		api.WriteErr(w, "latest reliable branch (LRB) has not been found")
		return
	}
	if r.URL.Query().Get("back") == "1" {
		pred := bd.Stem.Output.MustStemLock().PredecessorOutputID.TransactionID()
		if bd = srv.findBranch(pred); bd == nil {
			api.WriteErr(w, fmt.Sprintf("previous branch %s not found", pred.StringShort()))
			return
		}
	}
	resp, err := srv.oracleDataOf(bd)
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

func (srv *server) findBranch(branchID base.TransactionID) *multistate.BranchData {
	if !branchID.IsBranchTransaction() {
		return nil
	}
	for _, bd := range srv.BranchDataForSlot(branchID.Slot()) {
		if bd.Stem.ID.TransactionID() == branchID {
			return bd
		}
	}
	return nil
}

// oracleDataOf reads a branch's commitment off its stem and the oracle data from the txstore, checks
// one against the other and names each sequencer by its full chain ID, with its name and capital in
// the branch's state.
func (srv *server) oracleDataOf(bd *multistate.BranchData) (*api.OracleData, error) {
	branchID := bd.Stem.ID.TransactionID()
	dd, ok := bd.Stem.Output.DAGDeltaData()
	if !ok {
		return nil, fmt.Errorf("branch %s: stem carries no DAG delta data", branchID.StringShort())
	}
	ret := &api.OracleData{BranchID: branchID.StringHex(), Slot: branchID.Slot(), Committed: dd.HasOracleCommitment}
	if !ret.Committed || len(dd.OracleCommitment) == 0 {
		return ret, nil // uncommitted, or committed to empty oracle data
	}
	ret.Commitment = hex.EncodeToString(dd.OracleCommitment)
	data := srv.GetOracleData(branchID)
	if data == nil {
		return nil, fmt.Errorf("oracle data of branch %s is not available on this node", branchID.StringShort())
	}
	if !bytes.Equal(oracle.Commitment(data), dd.OracleCommitment) {
		srv.Log().Errorf("[oracle] stored oracle data of branch %s does not match its commitment", branchID.StringShort())
		return nil, fmt.Errorf("oracle data of branch %s is not available on this node", branchID.StringShort())
	}
	od, err := oracle.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("oracle data of branch %s: %w", branchID.StringShort(), err)
	}
	readable, err := multistate.NewReadable(srv.StateStore(), bd.Root)
	if err != nil {
		return nil, err
	}
	rdr := multistate.MakeSugared(readable)
	ids := make([]string, len(od.Dictionary))
	ret.Sequencers = make(map[string]api.OracleSequencer, len(od.Dictionary))
	for i, p := range od.Dictionary {
		chainID, err := oraclePrefixes.resolve(p, rdr)
		if err != nil {
			// a sequencer may declare a value and end its chain within the slot, so no state has it:
			// it goes by its prefix, and the values of the others are served
			srv.Log().Warnf("[oracle] branch %s: %v", branchID.StringShort(), err)
			ids[i] = hex.EncodeToString(p[:])
			ret.Sequencers[ids[i]] = api.OracleSequencer{}
			continue
		}
		ids[i] = chainID.StringHex()
		var info api.OracleSequencer
		if o, err := rdr.GetChainOutputWithID(chainID); err == nil {
			if sd, err := ledger.ParseSequencerData(o.Output); err == nil {
				info.Name = sd.Name()
			}
			info.Capital = strconv.FormatUint(ledger.Coverage(o.Output, o.ID, o.ID.Timestamp()), 10)
		}
		ret.Sequencers[ids[i]] = info
	}
	ret.Values = make(map[string]map[string]string, len(od.Keys))
	for _, k := range od.Keys {
		m := make(map[string]string, len(k.Entries))
		for _, e := range k.Entries {
			m[ids[e.Index]] = "0x" + hex.EncodeToString(e.Value)
		}
		ret.Values[string(k.Key)] = m
	}
	return ret, nil
}

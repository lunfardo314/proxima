package server

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/lunfardo314/proxima/api"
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

func (srv *server) getOracleData(w http.ResponseWriter, r *http.Request) {
	api.SetHeader(w)

	var branchID base.TransactionID
	if lst, ok := r.URL.Query()["branch"]; ok && len(lst) == 1 {
		var err error
		if branchID, err = base.TransactionIDFromHexString(lst[0]); err != nil {
			api.WriteErr(w, err.Error())
			return
		}
	} else {
		lrb := srv.GetLatestReliableBranch()
		if lrb == nil {
			api.WriteErr(w, "latest reliable branch (LRB) has not been found")
			return
		}
		branchID = lrb.Stem.ID.TransactionID()
	}
	resp, err := srv.oracleDataOf(branchID)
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

// oracleDataOf reads a branch's commitment off its stem and the oracle data from the txstore, checks
// one against the other and names each sequencer by its full chain ID.
func (srv *server) oracleDataOf(branchID base.TransactionID) (*api.OracleData, error) {
	if !branchID.IsBranchTransaction() {
		return nil, fmt.Errorf("%s is not a branch", branchID.StringShort())
	}
	var stemFound bool
	ret := &api.OracleData{BranchID: branchID.StringHex()}
	var commitment []byte
	for _, bd := range srv.BranchDataForSlot(branchID.Slot()) {
		if bd.Stem.ID.TransactionID() != branchID {
			continue
		}
		dd, ok := bd.Stem.Output.DAGDeltaData()
		if !ok {
			return nil, fmt.Errorf("branch %s: stem carries no DAG delta data", branchID.StringShort())
		}
		ret.Committed, commitment, stemFound = dd.HasOracleCommitment, dd.OracleCommitment, true
		break
	}
	if !stemFound {
		return nil, fmt.Errorf("branch %s not found", branchID.StringShort())
	}
	if !ret.Committed || len(commitment) == 0 {
		return ret, nil // uncommitted, or committed to empty oracle data
	}
	ret.Commitment = hex.EncodeToString(commitment)
	data := srv.GetOracleData(branchID)
	if data == nil {
		return nil, fmt.Errorf("oracle data of branch %s is not available on this node", branchID.StringShort())
	}
	if !bytes.Equal(oracle.Commitment(data), commitment) {
		srv.Log().Errorf("[oracle] stored oracle data of branch %s does not match its commitment", branchID.StringShort())
		return nil, fmt.Errorf("oracle data of branch %s is not available on this node", branchID.StringShort())
	}
	od, err := oracle.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("oracle data of branch %s: %w", branchID.StringShort(), err)
	}
	rdr, err := srv.LatestReliableState()
	if err != nil {
		return nil, err
	}
	ids := make([]string, len(od.Dictionary))
	for i, p := range od.Dictionary {
		chainID, err := oraclePrefixes.resolve(p, rdr)
		if err != nil {
			srv.Log().Errorf("[oracle] branch %s: %v", branchID.StringShort(), err)
			return nil, fmt.Errorf("oracle data of branch %s is not available: %w", branchID.StringShort(), err)
		}
		ids[i] = chainID.StringHex()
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

package server

import (
	"bytes"
	"cmp"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/oracle"
)

const (
	// prefixCacheTTL is how long a resolved sequencer prefix is kept after it was last used.
	prefixCacheTTL = 24 * time.Hour
	// oracleBranchTTL and oracleMaxBranches bound the cached branches: by time since last use, and
	// by number, for callers walking old branches.
	oracleBranchTTL   = 10 * time.Minute
	oracleMaxBranches = 64
	// oracleLRBTTL is how long the latest reliable branch is served without looking it up again.
	oracleLRBTTL = time.Second
)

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

	// oracleCache keeps the answers of the oracle endpoints (kb/oracle_page.md), so that a branch is
	// read once however many viewers it has. A branch never changes, so nothing is invalidated.
	oracleCache struct {
		prefixes prefixCache

		mutex    sync.Mutex
		branches map[base.TransactionID]*oracleCacheEntry

		lrbMutex sync.Mutex
		lrb      *multistate.BranchData
		lrbTime  time.Time
	}

	// oracleCacheEntry is set once by the request which found it missing, before ready is closed.
	oracleCacheEntry struct {
		ready    chan struct{}
		lastUsed time.Time // under the mutex of the cache
		answers  *oracleAnswers
		err      error
	}

	// oracleAnswers is what the endpoints answer for one branch. Shared between requests, read-only.
	oracleAnswers struct {
		full   *api.OracleData
		keys   *api.OracleKeys
		values map[string]*api.OracleValues
	}
)

// get returns the answers for the branch, calling load on a miss. Requests for a branch being loaded
// wait for it. An error goes to those waiting and is not kept: what is missing or fails now may be there
// for the next request.
func (c *oracleCache) get(branchID base.TransactionID, load func() (*oracleAnswers, error)) (*oracleAnswers, error) {
	c.mutex.Lock()
	now := time.Now()
	if e, ok := c.branches[branchID]; ok {
		e.lastUsed = now
		c.mutex.Unlock()
		<-e.ready
		return e.answers, e.err
	}
	c.makeRoom(now)
	e := &oracleCacheEntry{ready: make(chan struct{}), lastUsed: now, err: errors.New("loading oracle data failed")}
	c.branches[branchID] = e
	c.mutex.Unlock()

	// deferred, because the state store panics when it is closed under a request: the waiting ones
	// must be released then too
	defer func() {
		if e.err != nil {
			c.mutex.Lock()
			if c.branches[branchID] == e {
				delete(c.branches, branchID)
			}
			c.mutex.Unlock()
		}
		close(e.ready)
	}()
	e.answers, e.err = load()
	return e.answers, e.err
}

// makeRoom drops the expired branches and, at the cap, the least recently used one.
func (c *oracleCache) makeRoom(now time.Time) {
	if c.branches == nil {
		c.branches = make(map[base.TransactionID]*oracleCacheEntry)
	}
	var oldest base.TransactionID
	var oldestUsed time.Time
	for id, e := range c.branches {
		if now.Sub(e.lastUsed) > oracleBranchTTL {
			delete(c.branches, id)
		} else if oldestUsed.IsZero() || e.lastUsed.Before(oldestUsed) {
			oldest, oldestUsed = id, e.lastUsed
		}
	}
	if len(c.branches) >= oracleMaxBranches {
		delete(c.branches, oldest)
	}
}

// latestReliableBranch looks the branch up at most once per oracleLRBTTL: the lookup takes the lock
// of the branches module, shared with the attachers, and may commit a pending branch.
func (c *oracleCache) latestReliableBranch(find func() *multistate.BranchData) *multistate.BranchData {
	c.lrbMutex.Lock()
	defer c.lrbMutex.Unlock()

	if c.lrb == nil || time.Since(c.lrbTime) > oracleLRBTTL {
		c.lrb = find()
		c.lrbTime = time.Now()
	}
	return c.lrb
}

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

// oracleAnswersFor serves a request of any oracle endpoint: it finds the branch the request names,
// 'branch=<hex txid>' or the latest reliable one without it, 'back=1' for the previous branch on its
// lineage, and writes what pick takes from the branch's answers.
func (srv *server) oracleAnswersFor(w http.ResponseWriter, r *http.Request, pick func(a *oracleAnswers) any) {
	api.SetHeader(w)
	w.Header().Set("Cache-Control", "no-store")

	var branchID base.TransactionID
	var bd *multistate.BranchData // nil when not known yet
	var err error
	q := r.URL.Query()
	back := q.Get("back") == "1"
	lst, ok := q["branch"]
	explicit := ok && len(lst) == 1
	if explicit {
		if branchID, err = base.TransactionIDFromHexString(lst[0]); err != nil {
			api.WriteErr(w, err.Error())
			return
		}
		if back {
			if bd = srv.findBranch(branchID); bd == nil {
				api.WriteErr(w, fmt.Sprintf("branch %s not found", branchID.StringShort()))
				return
			}
		}
	} else {
		if bd = srv.oracle.latestReliableBranch(srv.GetLatestReliableBranch); bd == nil {
			api.WriteErr(w, "latest reliable branch (LRB) has not been found")
			return
		}
		branchID = bd.Stem.ID.TransactionID()
	}
	if back {
		branchID = bd.Stem.Output.MustStemLock().PredecessorOutputID.TransactionID()
		bd = nil
	}
	answers, err := srv.oracle.get(branchID, func() (*oracleAnswers, error) {
		if bd == nil {
			if bd = srv.findBranch(branchID); bd == nil {
				return nil, fmt.Errorf("branch %s not found", branchID.StringShort())
			}
		}
		return srv.oracleAnswersOf(bd)
	})
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	respBin, err := json.MarshalIndent(pick(answers), "", "  ")
	if err != nil {
		api.WriteErr(w, err.Error())
		return
	}
	if explicit {
		// a branch never changes, so neither does the answer
		w.Header().Set("Cache-Control", "public, max-age=3600")
	}
	srv.writeResponse(w, respBin)
}

// GET request format: '/api/v1/get_oracle_data?[branch=<hex txid>][&back=1]': the whole oracle data of
// the branch.
func (srv *server) getOracleData(w http.ResponseWriter, r *http.Request) {
	srv.oracleAnswersFor(w, r, func(a *oracleAnswers) any { return a.full })
}

// GET request format: '/api/v1/get_oracle_keys?[branch=<hex txid>][&back=1]': the oracle keys of the
// branch, each with the number of sequencers declaring it and their coverage.
func (srv *server) getOracleKeys(w http.ResponseWriter, r *http.Request) {
	srv.oracleAnswersFor(w, r, func(a *oracleAnswers) any { return a.keys })
}

// GET request format: '/api/v1/get_oracle_values?key=<key>[&branch=<hex txid>][&back=1]': the values of
// one oracle key of the branch, consolidated by value and by sequencer. No values for a key the
// branch does not have.
func (srv *server) getOracleValues(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if !oracle.ValidKey([]byte(key)) {
		api.SetHeader(w)
		w.Header().Set("Cache-Control", "no-store")
		api.WriteErr(w, fmt.Sprintf("'key' must be 1 to %d printable ASCII characters", oracle.MaxKeyLen))
		return
	}
	srv.oracleAnswersFor(w, r, func(a *oracleAnswers) any {
		if v, ok := a.values[key]; ok {
			return v
		}
		return &api.OracleValues{
			BranchID:  a.keys.BranchID,
			Slot:      a.keys.Slot,
			Committed: a.keys.Committed,
			Supply:    a.keys.Supply,
			OracleKey: api.OracleKey{Key: key, Coverage: "0"},
			ByValue:   []api.OracleValue{},
			Values:    [][4]string{},
		}
	})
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

// oracleAnswersOf reads a branch's commitment off its stem and the oracle data from the txstore, checks
// one against the other, names each sequencer by its full chain ID, with its name and coverage in the
// branch's state.
func (srv *server) oracleAnswersOf(bd *multistate.BranchData) (*oracleAnswers, error) {
	branchID := bd.Stem.ID.TransactionID()
	dd, ok := bd.Stem.Output.DAGDeltaData()
	if !ok {
		return nil, fmt.Errorf("branch %s: stem carries no DAG delta data", branchID.StringShort())
	}
	full := &api.OracleData{BranchID: branchID.StringHex(), Slot: branchID.Slot(), Committed: dd.HasOracleCommitment}
	if !full.Committed || len(dd.OracleCommitment) == 0 {
		return newOracleAnswers(full, bd.Supply, &oracle.Data{}, nil, nil), nil // uncommitted, or committed to empty oracle data
	}
	full.Commitment = hex.EncodeToString(dd.OracleCommitment)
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
	coverages := make([]uint64, len(od.Dictionary))
	full.Sequencers = make(map[string]api.OracleSequencer, len(od.Dictionary))
	for i, p := range od.Dictionary {
		chainID, err := srv.oracle.prefixes.resolve(p, rdr)
		if err != nil {
			// a sequencer may declare a value and end its chain within the slot, so no state has it:
			// it goes by its prefix, and the values of the others are served
			srv.Log().Warnf("[oracle] branch %s: %v", branchID.StringShort(), err)
			ids[i] = hex.EncodeToString(p[:])
			full.Sequencers[ids[i]] = api.OracleSequencer{}
			continue
		}
		ids[i] = chainID.StringHex()
		var info api.OracleSequencer
		o, err := rdr.GetChainOutputWithID(chainID)
		if err == nil {
			if sd, err := ledger.ParseSequencerData(o.Output); err == nil {
				info.Name = sd.Name()
			}
			coverages[i] = ledger.Coverage(o.Output, o.ID, o.ID.Timestamp())
			info.Capital = strconv.FormatUint(coverages[i], 10)
		} else if !errors.Is(err, multistate.ErrNotFound) {
			return nil, err
		}
		full.Sequencers[ids[i]] = info
	}
	return newOracleAnswers(full, bd.Supply, od, ids, coverages), nil
}

// newOracleAnswers completes full with the values of od and derives the answers per key from it. ids
// and coverages are those of the sequencers in the dictionary of od, in its order.
func newOracleAnswers(full *api.OracleData, supply uint64, od *oracle.Data, ids []string, coverages []uint64) *oracleAnswers {
	ret := &oracleAnswers{
		full:   full,
		keys:   &api.OracleKeys{BranchID: full.BranchID, Slot: full.Slot, Committed: full.Committed, Supply: strconv.FormatUint(supply, 10), Keys: []api.OracleKey{}},
		values: make(map[string]*api.OracleValues, len(od.Keys)),
	}
	if od.IsEmpty() {
		return ret
	}
	full.Values = make(map[string]map[string]string, len(od.Keys))
	for _, k := range od.Keys {
		// entries by coverage descending; the dictionary, and so the index, is in the order of the IDs
		entries := slices.Clone(k.Entries)
		slices.SortFunc(entries, func(a, b oracle.Entry) int {
			return cmp.Or(cmp.Compare(coverages[b.Index], coverages[a.Index]), cmp.Compare(a.Index, b.Index))
		})
		type tally struct {
			value    string
			num      int
			coverage uint64
		}
		byValue := make(map[string]*tally)
		var total uint64
		m := make(map[string]string, len(entries))
		v := &api.OracleValues{BranchID: full.BranchID, Slot: full.Slot, Committed: true, Supply: ret.keys.Supply}
		for _, e := range entries {
			id, value := ids[e.Index], hex.EncodeToString(e.Value)
			m[id] = "0x" + value
			v.Values = append(v.Values, [4]string{id, full.Sequencers[id].Name, value, full.Sequencers[id].Capital})
			if byValue[value] == nil {
				byValue[value] = &tally{value: value}
			}
			byValue[value].num++
			byValue[value].coverage += coverages[e.Index]
			total += coverages[e.Index]
		}
		for _, t := range slices.SortedFunc(maps.Values(byValue), func(a, b *tally) int {
			return cmp.Or(cmp.Compare(b.coverage, a.coverage), cmp.Compare(a.value, b.value))
		}) {
			v.ByValue = append(v.ByValue, api.OracleValue{Value: t.value, NumSequencers: t.num, Coverage: strconv.FormatUint(t.coverage, 10)})
		}
		v.OracleKey = api.OracleKey{Key: string(k.Key), NumSequencers: len(entries), Coverage: strconv.FormatUint(total, 10)}
		ret.keys.Keys = append(ret.keys.Keys, v.OracleKey)
		ret.values[v.Key] = v
		full.Values[v.Key] = m
	}
	return ret
}

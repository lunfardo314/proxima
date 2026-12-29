package server

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

// oracleEnv serves two branches on the genesis state, tip and its predecessor, and counts what the
// oracle endpoints read.
type oracleEnv struct {
	environment
	store                         global.Store
	tip, pred                     *multistate.BranchData
	data                          map[base.TransactionID][]byte
	lrbLookups, lookups, dataRead int
}

func (e *oracleEnv) Log() *zap.SugaredLogger  { return zap.NewNop().Sugar() }
func (e *oracleEnv) StateStore() global.Store { return e.store }
func (e *oracleEnv) GetLatestReliableBranch() *multistate.BranchData {
	e.lrbLookups++
	return e.tip
}
func (e *oracleEnv) BranchDataForSlot(slot uint32) (ret []*multistate.BranchData) {
	e.lookups++
	for _, bd := range []*multistate.BranchData{e.tip, e.pred} {
		if bd.Stem.ID.Slot() == slot {
			ret = append(ret, bd)
		}
	}
	return
}
func (e *oracleEnv) GetOracleData(branch base.TransactionID) []byte {
	e.dataRead++
	return e.data[branch]
}

// testSupply is the total supply on the test branches.
const testSupply = 5_000_000

// testBranch is a branch on the given state whose stem carries the commitment, nil for a stem without
// one, and names pred as its predecessor.
func testBranch(slot uint32, root common.VCommitment, commitment []byte, committed bool, pred base.OutputID) *multistate.BranchData {
	stem := ledger.NewOutput(func(o *ledger.OutputBuilder) {
		o.WithAmounts(0).WithLock(&ledger.StemLock{PredecessorOutputID: pred})
		o.PutConstraint((&ledger.DAGDeltaData{
			BaselineRoot: root.Bytes(), OracleCommitment: commitment, HasOracleCommitment: committed,
		}).Bytes(), ledger.ConstraintIndexChain)
	})
	id := base.RandomTransactionID(true, 1, base.T(slot, 0)) // two outputs, the stem at 1
	return &multistate.BranchData{
		RootRecord: multistate.RootRecord{Root: root},
		Supply:     testSupply,
		Stem:       &ledger.OutputWithID{ID: base.MustNewOutputID(id, 1), Output: stem},
	}
}

func getOracle(t *testing.T, handler http.HandlerFunc, query string, resp any) http.Header {
	rec := httptest.NewRecorder()
	handler(rec, httptest.NewRequest("GET", "/?"+query, nil))
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), resp))
	return rec.Header()
}

// The three endpoints on a real state: the bootstrap sequencer resolves to its ID, name and coverage, a
// sequencer the state does not have goes by its prefix with no coverage, and a branch is read once
// however many requests there are.
func TestOracleEndpoints(t *testing.T) {
	ledger.InitWithTestingLedgerData()
	store := common.NewInMemoryKVStore()
	bootstrapID, root := multistate.InitStateStoreFromGlobals(store)
	rdr := multistate.MakeSugared(multistate.MustNewReadable(store, root))
	o, err := rdr.GetChainOutputWithID(bootstrapID)
	require.NoError(t, err)
	coverage := strconv.FormatUint(ledger.Coverage(o.Output, o.ID, o.ID.Timestamp()), 10)

	const oddKey = "a&b%+#" // every character of a key is legal in it, URL syntax included
	ghost := base.ChainID{0xFF, 1, 2, 3, 4, 5, 6, 7, 8}
	data := oracle.Build([]oracle.Declaration{
		{SequencerID: bootstrapID, Capital: 10, Pairs: []oracle.Pair{{Key: []byte("vote1"), Value: []byte{1}}, {Key: []byte(oddKey), Value: []byte("x")}}},
		{SequencerID: ghost, Capital: 5, Pairs: []oracle.Pair{{Key: []byte("vote1"), Value: []byte{0}}}},
	}).Bytes()
	pred := testBranch(10, root, nil, true, base.OutputID{})
	tip := testBranch(11, root, oracle.Commitment(data), true, pred.Stem.ID)
	tipID, predID := tip.Stem.ID.TransactionID(), pred.Stem.ID.TransactionID()
	env := &oracleEnv{store: store, tip: tip, pred: pred, data: map[base.TransactionID][]byte{}}
	srv := &server{environment: env}

	// not written yet: an error, which is not kept
	var keys api.OracleKeys
	h := getOracle(t, srv.getOracleKeys, "", &keys)
	require.Contains(t, keys.Error.Error, "not available")
	require.Equal(t, "no-store", h.Get("Cache-Control"))
	env.data[tipID] = data

	keys = api.OracleKeys{}
	h = getOracle(t, srv.getOracleKeys, "", &keys)
	require.Empty(t, keys.Error.Error)
	require.Equal(t, "no-store", h.Get("Cache-Control"), "the latest reliable branch changes")
	require.Equal(t, tipID.StringHex(), keys.BranchID)
	require.True(t, keys.Committed)
	require.Equal(t, strconv.Itoa(testSupply), keys.Supply)
	require.Equal(t, []api.OracleKey{{Key: "vote1", NumSequencers: 2, Coverage: coverage}, {Key: oddKey, NumSequencers: 1, Coverage: coverage}}, keys.Keys)

	var values api.OracleValues
	h = getOracle(t, srv.getOracleValues, "key=vote1&branch="+tipID.StringHex(), &values)
	require.Empty(t, values.Error.Error)
	require.Contains(t, h.Get("Cache-Control"), "max-age")
	require.Equal(t, keys.Keys[0], values.OracleKey, "both endpoints give the same totals")
	require.Equal(t, keys.Supply, values.Supply)
	require.Equal(t, []api.OracleValue{{Value: "01", NumSequencers: 1, Coverage: coverage}, {Value: "00", NumSequencers: 1, Coverage: "0"}}, values.ByValue)
	sd, err := ledger.ParseSequencerData(o.Output)
	require.NoError(t, err)
	require.Equal(t, [][4]string{{bootstrapID.StringHex(), sd.Name(), "01", coverage}, {hex.EncodeToString(ghost[:8]), "", "00", ""}}, values.Values)

	values = api.OracleValues{}
	getOracle(t, srv.getOracleValues, "key="+url.QueryEscape(oddKey), &values)
	require.Equal(t, oddKey, values.Key)
	require.Len(t, values.Values, 1)

	var full api.OracleData
	getOracle(t, srv.getOracleData, "", &full)
	require.Equal(t, map[string]map[string]string{
		"vote1": {bootstrapID.StringHex(): "0x01", hex.EncodeToString(ghost[:8]): "0x00"},
		oddKey:  {bootstrapID.StringHex(): "0x78"},
	}, full.Values)
	require.Equal(t, coverage, full.Sequencers[bootstrapID.StringHex()].Capital)

	require.Equal(t, 2, env.dataRead, "once before the data was there, once after")
	require.Equal(t, 1, env.lrbLookups, "looked up at most once a second")
	require.Zero(t, env.lookups, "the branch is known by the lookup of the reliable one")

	// a key the branch does not have, and what is not a key
	rec := httptest.NewRecorder()
	srv.getOracleValues(rec, httptest.NewRequest("GET", "/?key=nokey", nil))
	require.Contains(t, rec.Body.String(), `"by_value": []`)
	require.Contains(t, rec.Body.String(), `"values": []`)
	require.Contains(t, rec.Body.String(), `"supply": "5000000"`)
	for _, q := range []string{"", "key=", "key=123456789", "key=a+b"} {
		values = api.OracleValues{}
		getOracle(t, srv.getOracleValues, q, &values)
		require.Contains(t, values.Error.Error, "'key' must be", "%q", q)
	}

	// the branch before: committed to nothing
	for _, q := range []string{"back=1", "back=1&branch=" + tipID.StringHex(), "branch=" + predID.StringHex()} {
		rec = httptest.NewRecorder()
		srv.getOracleKeys(rec, httptest.NewRequest("GET", "/?"+q, nil))
		require.Contains(t, rec.Body.String(), `"keys": []`)
		require.Contains(t, rec.Body.String(), `"committed": true`)
		require.Contains(t, rec.Body.String(), predID.StringHex())
	}

	// branches the node does not know
	unknown := base.RandomTransactionID(true, 1, base.T(12, 0))
	for _, q := range []string{"branch=zz", "branch=" + unknown.StringHex()} {
		keys = api.OracleKeys{}
		h = getOracle(t, srv.getOracleKeys, q, &keys)
		require.NotEmpty(t, keys.Error.Error)
		require.Equal(t, "no-store", h.Get("Cache-Control"))
	}

	// a branch without the commitment
	env.tip = testBranch(13, root, nil, false, tip.Stem.ID)
	srv = &server{environment: env}
	keys = api.OracleKeys{}
	getOracle(t, srv.getOracleKeys, "", &keys)
	require.Empty(t, keys.Error.Error)
	require.False(t, keys.Committed)

	// data which is not what the branch commits to
	env.tip = testBranch(14, root, make([]byte, 32), true, tip.Stem.ID)
	env.data[env.tip.Stem.ID.TransactionID()] = data
	srv = &server{environment: env}
	keys = api.OracleKeys{}
	getOracle(t, srv.getOracleKeys, "", &keys)
	require.Contains(t, keys.Error.Error, "not available")
}

// The consolidation of one key: values by coverage, not by the number of sequencers, equal coverage by
// value bytes; declarations by coverage, then by sequencer ID; the parts add up to the key.
func TestOracleConsolidation(t *testing.T) {
	entry := func(i uint16, v string) oracle.Entry { return oracle.Entry{Index: i, Value: []byte(v)} }
	od := &oracle.Data{
		Dictionary: make([]oracle.Prefix, 5),
		Keys: []oracle.KeyValues{{Key: []byte("k"), Entries: []oracle.Entry{
			entry(0, "no"), entry(1, "yes"), entry(2, "no"), entry(3, "abs"), entry(4, "0"),
		}}},
	}
	full := &api.OracleData{Committed: true, Sequencers: map[string]api.OracleSequencer{
		"a": {Name: "A", Capital: "10"}, "b": {Name: "B", Capital: "100"}, "c": {Name: "C", Capital: "10"},
		"d": {Name: "D", Capital: "20"}, "e": {Name: "E", Capital: "1"},
	}}
	a := newOracleAnswers(full, 1000, od, []string{"a", "b", "c", "d", "e"}, []uint64{10, 100, 10, 20, 1})
	h := func(s string) string { return hex.EncodeToString([]byte(s)) }
	v := a.values["k"]
	require.Equal(t, []api.OracleValue{
		{Value: h("yes"), NumSequencers: 1, Coverage: "100"},
		{Value: h("abs"), NumSequencers: 1, Coverage: "20"},
		{Value: h("no"), NumSequencers: 2, Coverage: "20"},
		{Value: h("0"), NumSequencers: 1, Coverage: "1"},
	}, v.ByValue)
	require.Equal(t, [][4]string{
		{"b", "B", h("yes"), "100"}, {"d", "D", h("abs"), "20"}, {"a", "A", h("no"), "10"}, {"c", "C", h("no"), "10"}, {"e", "E", h("0"), "1"},
	}, v.Values)
	require.Equal(t, api.OracleKey{Key: "k", NumSequencers: 5, Coverage: "141"}, v.OracleKey)
	require.Equal(t, []api.OracleKey{v.OracleKey}, a.keys.Keys)
}

// Requests meeting at a branch not cached yet load it once; failures, a panic included, release those
// waiting and are not kept; the number of branches and their age are bounded.
func TestOracleCache(t *testing.T) {
	var c oracleCache
	id := func(slot uint32) base.TransactionID { return base.RandomTransactionID(true, 1, base.T(slot, 0)) }
	answers := &oracleAnswers{}
	ok := func() (*oracleAnswers, error) { return answers, nil }
	fresh := func() (*oracleAnswers, error) { return nil, errors.New("loaded again") }

	var loads atomic.Int32
	var wg sync.WaitGroup
	branch := id(1)
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := c.get(branch, func() (*oracleAnswers, error) {
				loads.Add(1)
				time.Sleep(50 * time.Millisecond)
				return answers, nil
			})
			if err != nil || got != answers {
				t.Errorf("unexpected answer: %v, %v", got, err)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, loads.Load())

	failed := id(2)
	_, err := c.get(failed, fresh)
	require.Error(t, err)
	_, err = c.get(failed, ok)
	require.NoError(t, err)

	// a request waiting for a load which panics gets an error
	panicking, entered, waiting := id(3), make(chan struct{}), make(chan error, 1)
	go func() {
		<-entered
		_, err := c.get(panicking, ok)
		waiting <- err
	}()
	require.Panics(t, func() {
		_, _ = c.get(panicking, func() (*oracleAnswers, error) {
			close(entered)
			time.Sleep(100 * time.Millisecond)
			panic("database closed")
		})
	})
	require.Error(t, <-waiting)
	_, err = c.get(panicking, ok)
	require.NoError(t, err)

	// at the cap the least recently used goes, and the one in use stays
	for i := range uint32(3 * oracleMaxBranches) {
		_, err = c.get(id(100+i), ok)
		require.NoError(t, err)
		_, err = c.get(branch, fresh)
		require.NoError(t, err)
		require.LessOrEqual(t, len(c.branches), oracleMaxBranches)
	}

	// an expired branch goes with the next one loaded
	c.branches[branch].lastUsed = time.Now().Add(-2 * oracleBranchTTL)
	_, err = c.get(id(1000), ok)
	require.NoError(t, err)
	require.NotContains(t, c.branches, branch)
}

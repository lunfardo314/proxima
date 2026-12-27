package branches

import (
	"testing"

	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

type addPendingEnv struct {
	*global.Global
	store global.Store
}

func (e *addPendingEnv) StateStore() global.Store     { return e.store }
func (e *addPendingEnv) NotifyBranchCommitted(uint32) {}
func (e *addPendingEnv) RequestPrune()                {}

// Adding a known branch changes nothing: a stored one stays stored, whether it is cached or only in the
// database, and a pending one keeps its first data.
func TestAddPendingBranchKeepsKnownBranch(t *testing.T) {
	ledger.InitWithTestingLedgerData()
	t.Cleanup(ledger.ResetForTesting)

	stateStore := common.NewInMemoryKVStore()
	multistate.InitStateStoreFromGlobals(stateStore)
	_, genesis := multistate.FetchEarliestBranchIDList(stateStore)
	require.NotEmpty(t, genesis)
	stored := genesis[0]

	b := New(&addPendingEnv{Global: global.NewDefault(), store: stateStore})
	newPending := func() *PendingBranchCommit {
		return &PendingBranchCommit{
			Mutations:     multistate.NewMutations(),
			RootRecParams: &multistate.RootRecordParams{},
		}
	}

	// in the database only
	stem := multistate.FetchBranchDataMulti(stateStore, multistate.FetchRootRecords(stateStore, stored.Slot())...)[0].Stem
	require.NotContains(t, b.m, stored)
	b.AddPendingBranch(stored, newPending(), stem, nil)
	require.False(t, b.IsPending(stored))
	require.NotNil(t, b.Get(stored).Root)

	// in the cache
	b.AddPendingBranch(stored, newPending(), stem, nil)
	require.False(t, b.IsPending(stored))
	require.NotNil(t, b.Get(stored).Root)

	// pending: the first one stays
	pendingID := base.RandomTransactionID(true, 1, base.T(stored.Slot()+1, 0))
	first := newPending()
	b.AddPendingBranch(pendingID, first, stem, nil)
	b.AddPendingBranch(pendingID, newPending(), stem, nil)
	require.Same(t, first, b.pending[pendingID])
}

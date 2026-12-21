package multistate

import (
	"testing"
	"time"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/unitrie/common"
	"github.com/stretchr/testify/require"
)

// ScanState looks the stem and the chains up in the state's indices. The lookups take the reader's
// lock, so they must not run inside the iteration, which holds it: the scan would never return.
func TestScanState(t *testing.T) {
	ledger.InitWithTestingLedgerData()
	store := common.NewInMemoryKVStore()
	seqID, root := InitStateStoreFromGlobals(store)

	done := make(chan *ScannedState, 1)
	go func() { done <- MustNewReadable(store, root).ScanState() }()
	select {
	case scanned := <-done:
		require.Empty(t, scanned.Inconsistencies)
		require.Equal(t, base.GenesisStemOutputID(), scanned.Stem.ID)
		require.Contains(t, scanned.Chains, seqID)
		require.EqualValues(t, ledger.L(0).InitialSupply, scanned.Supply)
	case <-time.After(10 * time.Second):
		t.Fatal("ScanState did not return")
	}
}

// The supply summary covers sequencers that issued branches in the range and have ended their chain
// since: they have no output in the latest state, and are reported with an end balance of 0. The
// branches are written straight into the store: slot 1 by a second sequencer, slot 2 by the genesis
// one, whose state no longer has the second sequencer's chain.
func TestSummarySupplyWithEndedSequencer(t *testing.T) {
	ledger.InitWithTestingLedgerData()
	store := common.NewInMemoryKVStore()
	genesisSeqID, root := InitStateStoreFromGlobals(store)

	seqOutWithID, err := MakeSugared(MustNewReadable(store, root)).GetChainOutputWithID(genesisSeqID)
	require.NoError(t, err)
	seqOut := seqOutWithID.Output
	balance := seqOut.TokenBalance()
	supply := ledger.L(0).InitialSupply

	// the second sequencer's output is the genesis one with a chain origin of its own
	branch1 := base.RandomTransactionID(true, 1, base.T(1, 0))
	branch2 := base.RandomTransactionID(true, 1, base.T(2, 0))
	endedOid := base.MustNewOutputID(branch1, 0)
	endedID := base.MakeOriginChainID(endedOid)

	endedOut := seqOut.Clone(func(o *ledger.OutputBuilder) {
		o.PutConstraint(ledger.NewChainOrigin(1).Bytes(), ledger.ConstraintIndexChain)
	})

	stem := func(pred base.OutputID, supply uint64) *ledger.Output {
		return ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithAmounts(0).WithLock(&ledger.StemLock{PredecessorOutputID: pred, TotalSupply: supply, TotalCoverage: supply})
			o.PutConstraint((&ledger.DAGDeltaData{BaselineRoot: make([]byte, ledger.TrieHashSize)}).Bytes(), ledger.ConstraintIndexChain)
		})
	}
	stem1, stem2 := base.MustNewOutputID(branch1, 1), base.MustNewOutputID(branch2, 1)

	muts := NewMutations()
	muts.InsertDelOutputMutation(base.GenesisStemOutputID())
	muts.InsertAddOutputMutation(endedOid, endedOut)
	muts.InsertAddOutputMutation(stem1, stem(base.GenesisStemOutputID(), supply+balance))
	upd := MustNewUpdatable(store, root)
	upd.MustUpdate(muts, &RootRecordParams{StemOutputID: stem1, SeqID: endedID, SlotInflation: balance})

	muts = NewMutations()
	muts.InsertDelOutputMutation(stem1)
	muts.InsertDelOutputMutation(endedOid)
	muts.InsertDelChainMutation(endedID)
	muts.InsertAddOutputMutation(stem2, stem(stem1, supply))
	upd = MustNewUpdatable(store, upd.Root())
	upd.MustUpdate(muts, &RootRecordParams{StemOutputID: stem2, SeqID: genesisSeqID, Burned: balance})

	summary := FetchSummarySupply(store, 10)
	require.Equal(t, 3, summary.NumberOfBranches)
	ended := summary.InfoPerSeqID[endedID]
	require.Equal(t, 1, ended.NumBranches)
	require.Zero(t, ended.EndBalance)
	require.Equal(t, base.OutputID{}, ended.StemInTheHeaviest)
	require.Equal(t, balance, summary.InfoPerSeqID[genesisSeqID].EndBalance)
	require.NotEmpty(t, summary.Lines().String(), "the summary prints")
}

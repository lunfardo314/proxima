package tests

import (
	"fmt"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/util/vrf"
	"github.com/stretchr/testify/require"
)

// A network of sequencers under the production eligibility gate of library upgrade 9: in each slot
// a sequencer may branch only if its draw passes, about one slot in three. The harness's sequencers
// share one key besides the bootstrap's, so they draw alike: two independent draws, and about four
// slots in nine have no eligible branch, runs of several empty slots included. The network must keep
// going: after empty slots
// an eligible sequencer branches from its milestone of the parent's slot, the latest reliable branch
// stays close to the clock, every branch on its lineage passes the gate, and every sequencer's
// capital reaches the lineage.
func TestUpgrade9NetworkUnderGate(t *testing.T) {
	const (
		nSequencers = 4 // in addition to bootstrap
		runSlots    = 40
	)
	extraLedgerOptions = []ledger.ParametersOption{ledger.WithProductionBranchGate()}
	t.Cleanup(func() {
		extraLedgerOptions = nil
		reinitTestLedger()
	})
	td := initMultiSequencerTest(t, nSequencers, true)
	require.Equal(t, ledger.ProductionBranchEligibilityGate, ledger.BranchEligibilityGate)

	td.startSequencersWithTimeout(1000)
	time.Sleep(runSlots * ledger.SlotDuration())

	lrb := td.wrk.Branches().FindLatestReliableBranch()
	require.NotNil(t, lrb)
	nowSlot := ledger.TimeNow().Slot
	startSlot := nowSlot - runSlots + 5

	var branches, gaps int
	prevSlot := uint32(0)
	issuers := make(map[base.ChainID]int)
	multistate.IterateBranchChainBack(td.wrk.StateStore(), lrb, func(branchID *base.TransactionID, bd *multistate.BranchData) bool {
		if branchID.Slot() < startSlot {
			return false
		}
		stem, ok := bd.Stem.Output.StemLock()
		require.True(t, ok)
		beta, err := vrf.ProofToHash(stem.VRFProof)
		require.NoError(t, err)
		require.True(t, ledger.BranchEligible(beta), "branch %s on the lineage is not eligible", branchID.StringShort())
		if prevSlot != 0 && prevSlot-branchID.Slot() > 1 {
			gaps += int(prevSlot-branchID.Slot()) - 1
		}
		prevSlot = branchID.Slot()
		branches++
		issuers[bd.SequencerID]++
		return true
	})
	t.Logf("slots %d..%d: %d branches on the lineage, %d empty slots, LRB at slot %d (now %d), issuers %d",
		startSlot, nowSlot, branches, gaps, lrb.Stem.ID.Slot(), nowSlot, len(issuers))

	// every branch the node holds per slot, on the lineage or not, for the record
	perSlot := ""
	for slot := startSlot; slot <= lrb.Stem.ID.Slot(); slot++ {
		perSlot += fmt.Sprintf(" %d:%d", slot, len(td.wrk.Branches().BranchDataForSlot(slot)))
	}
	t.Logf("branches held per slot:%s", perSlot)

	require.LessOrEqual(t, nowSlot-lrb.Stem.ID.Slot(), uint32(6), "the latest reliable branch falls behind the clock")
	require.Greater(t, branches, (runSlots-5)/4, "too few branches on the lineage")
	require.Greater(t, len(issuers), 1, "branches come from one sequencer only")

	// every sequencer's chain output in the latest reliable branch is recent: its capital reaches the lineage
	rdr := multistate.MustNewSugaredReadableState(td.wrk.StateStore(), lrb.Root)
	for _, o := range td.chainOrigins {
		out, err := rdr.GetChainOutputWithID(o.ChainID)
		require.NoError(t, err)
		require.Greater(t, out.ID.Slot()+10, lrb.Stem.ID.Slot(), "sequencer %s left behind", o.ChainID.StringShort())
	}
	require.True(t, td.stopAndWait(5*time.Second))
}

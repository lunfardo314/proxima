package tests

import (
	"sync"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/sequencer"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/stretchr/testify/require"
)

// A network of sequencers under the eligibility gate of library upgrade 9, in proportion to capital:
// the harness's sequencers hold little beside the bootstrap chain, which holds most of the supply and
// may always branch, so most slots go to the bootstrap chain and the others branch now and then. The
// network must keep going with quiet sequencers (the default) and with never_lazy: the latest
// reliable branch stays close to the clock, and every sequencer's capital reaches the lineage.
func TestUpgrade9NetworkUnderGate(t *testing.T) {
	// quiet sequencers (the default) issue fewer milestones than with never_lazy
	quiet := runNetworkUnderGate(t, false)
	full := runNetworkUnderGate(t, true)
	t.Logf("milestones per sequencer and slot: quiet %.2f, never lazy %.2f", quiet.perSeqSlot(), full.perSeqSlot())
	// fewer milestones with lazy mode on is logged, not asserted: under load more entries miss the
	// leading milestones and revert, which narrows the difference
}

type networkRun struct {
	milestones, sequencers, slots int
}

func (r networkRun) perSeqSlot() float64 {
	return float64(r.milestones) / float64(r.sequencers*r.slots)
}

func runNetworkUnderGate(t *testing.T, neverLazy bool) (ret networkRun) {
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
	require.False(t, ledger.BranchGateOff)
	if neverLazy {
		td.seqOptions = []sequencer.ConfigOption{sequencer.WithNeverLazy}
	}

	td.startSequencersWithTimeout(1000)
	var mutex sync.Mutex
	for _, seq := range td.sequencers {
		seq.OnMilestoneSubmittedVID(func(ms *vertex.WrappedTx) {
			if ms.IsBranchTransaction() {
				return
			}
			mutex.Lock()
			defer mutex.Unlock()
			ret.milestones++
		})
	}
	ret.sequencers, ret.slots = nSequencers, runSlots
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
		if prevSlot != 0 && prevSlot-branchID.Slot() > 1 {
			gaps += int(prevSlot-branchID.Slot()) - 1
		}
		prevSlot = branchID.Slot()
		branches++
		issuers[bd.SequencerID]++
		return true
	})
	t.Logf("never_lazy %v, slots %d..%d: %d branches on the lineage, %d empty slots, LRB at slot %d (now %d), issuers %d",
		neverLazy, startSlot, nowSlot, branches, gaps, lrb.Stem.ID.Slot(), nowSlot, len(issuers))

	require.LessOrEqual(t, nowSlot-lrb.Stem.ID.Slot(), uint32(6), "the latest reliable branch falls behind the clock")
	require.Greater(t, branches, (runSlots-5)/2, "too few branches on the lineage")

	// every sequencer's chain output in the latest reliable branch is recent: its capital reaches the lineage
	rdr := multistate.MustNewSugaredReadableState(td.wrk.StateStore(), lrb.Root)
	for _, o := range td.chainOrigins {
		out, err := rdr.GetChainOutputWithID(o.ChainID)
		require.NoError(t, err)
		require.Greater(t, out.ID.Slot()+10, lrb.Stem.ID.Slot(), "sequencer %s left behind", o.ChainID.StringShort())
	}
	require.True(t, td.stopAndWait(5*time.Second))
	return
}

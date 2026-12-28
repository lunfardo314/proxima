package tests

import (
	"sync"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// A sequencer drawn for the next branch leaves out the closing milestone, so that its final one at the
// last non-branch tick can still raise the coverage; one that is not drawn votes in the zone, which the
// shared coverage of the finals rests on. The test runs a network under the production gate and looks
// at the milestones each sequencer issued in the pre-branch zone of the slot before each of its branches.
func TestFinalMilestoneSchedule(t *testing.T) {
	const (
		nSequencers = 6 // in addition to bootstrap
		runSlots    = 100
	)
	extraLedgerOptions = []ledger.ParametersOption{ledger.WithProductionBranchGate()}
	t.Cleanup(func() {
		extraLedgerOptions = nil
		reinitTestLedger()
	})
	td := initMultiSequencerTest(t, nSequencers, true)
	require.False(t, ledger.BranchGateOff)
	lib := ledger.L(base.MaxSlot)
	zoneStart := base.MaxTickValue + 1 - lib.PreBranchConsolidationTicks

	type inSlot struct {
		seqID base.ChainID
		slot  uint32
	}
	var mutex sync.Mutex
	zone := make(map[inSlot][]uint8) // ticks of the milestones in the pre-branch zone
	branches := make(map[inSlot]bool)
	td.startSequencersWithTimeout(1000)
	// the harness's sequencers hold too little to be drawn often; the bootstrap chain, judged by the same
	// formula, holds most of the supply and is drawn in nearly every slot
	for _, seq := range append([]testSequencer{td.bootstrapSeq}, td.sequencers...) {
		seqID := seq.SequencerID()
		seq.OnMilestoneSubmittedVID(func(ms *vertex.WrappedTx) {
			mutex.Lock()
			defer mutex.Unlock()
			k := inSlot{seqID, ms.Slot()}
			if ms.IsBranchTransaction() {
				branches[k] = true
			} else if ms.Timestamp().Tick >= zoneStart {
				zone[k] = append(zone[k], ms.Timestamp().Tick)
			}
		})
	}
	time.Sleep(runSlots * ledger.SlotDuration())
	require.True(t, td.stopAndWait(5*time.Second))

	mutex.Lock()
	defer mutex.Unlock()
	// before the lottery starts there is no gate, every sequencer branches and keeps its closing
	lotterySlot := uint32(ledger.LotteryStartOffset)
	var drawn, closed, final, votes int
	for k := range branches {
		if k.slot <= lotterySlot {
			continue
		}
		drawn++
		for _, tick := range zone[inSlot{k.seqID, k.slot - 1}] {
			if tick < lib.LastNonBranchTick() {
				closed++
			} else {
				final++
			}
		}
	}
	for k := range zone {
		if k.slot > lotterySlot && !branches[inSlot{k.seqID, k.slot + 1}] {
			votes++
		}
	}
	t.Logf("branches %d, with a closing before %d, with a final %d; votes in slots without a branch %d", drawn, closed, final, votes)
	require.Positive(t, drawn)
	require.Positive(t, votes)
	require.Greater(t, final, drawn*3/4)
	// the bootstrap chain closes in the few slots it is not drawn, and a zone milestone moving a chain to
	// another branch redraws
	require.LessOrEqual(t, closed, drawn/10)
}

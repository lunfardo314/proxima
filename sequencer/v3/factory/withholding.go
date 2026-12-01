package factory

import (
	"bytes"
	"fmt"
	"slices"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/util/set"
)

// maxForkScan bounds how many milestones of one chain in one slot the fork clause reads.
const maxForkScan = 256

// withheldBranch tells whether the first move should pass over the branch because its chain
// predecessor was withheld (library upgrade 7, the sequencer's withholding policy): the chain
// entered the previous slot from an output two or more slots older than the branch; or, from
// the upgrade on, its final milestone reached this node only after the slot boundary; or the chain
// published, in the previous slot, a milestone committing to another bid than the final's. Each lets
// the branch bring in what the others had no chance to see: capital kept out of the slot, or a bid
// chosen after the branches. Where the DAG cannot tell, the branch is followed. Later in the slot
// such a lineage is followed as any other.
func withheldBranch(br *vertex.WrappedTx) (withheld bool, reason string) {
	slot := br.Slot()
	if !br.IsBranchTransaction() || slot == 0 {
		return false, ""
	}
	noReattach := func(base.TransactionID) *vertex.WrappedTx { return nil }
	final := br.SequencerPredecessor(noReattach)
	if final == nil {
		return false, ""
	}
	prevSlot := slot - 1

	// the chain must reach back to its own branch of the previous slot or to an output of the slot
	// before it: a sequencer whose branch lost cannot extend that branch on the winner's lineage and
	// re-enters from its own last milestone, which most chains do every slot. entry is the milestone
	// whose output the chain entered the previous slot from.
	var entry *vertex.WrappedTx
	for cur := final; ; {
		if cur.Slot() < prevSlot {
			if cur.Slot()+1 < prevSlot {
				return true, "the chain entered the previous slot from an output two or more slots back"
			}
			entry = cur
			break
		}
		if cur.IsBranchTransaction() {
			entry = cur
			break
		}
		pred := cur.SequencerPredecessor(noReattach)
		if pred == nil {
			break
		}
		cur = pred
	}

	if !ledger.L(slot).HasUpgrade7() {
		return false, ""
	}
	if seen, ok := final.FirstSeen(); ok && seen.After(ledger.ClockTime(base.T(slot, 0))) {
		return true, "its final milestone arrived after the slot boundary"
	}
	if ledger.L(slot).HasUpgrade9() {
		// from library upgrade 9 the bonus is fixed: there is no bid to fork
		return false, ""
	}

	// a fork of the chain in the previous slot committing to another bid: with several published
	// commitments the issuer could choose its bid after seeing the others' branches. The reference
	// sequencer commits to the same bid on every milestone of a slot, so its restarts and carries
	// pass.
	want := bidCommitmentOf(final)
	seqID := br.SequencerID.Load()
	if entry == nil || want == nil || seqID == nil {
		return false, ""
	}
	queue := []*vertex.WrappedTx{entry}
	for visited := 0; len(queue) > 0 && visited < maxForkScan; {
		v := queue[0]
		queue = queue[1:]
		for c := range v.ConsumersOf(v.SequencerWrappedOutput().Index) {
			if !c.IsSequencerTransaction() || c.IsBranchTransaction() || c.Slot() != prevSlot {
				continue
			}
			if cid := c.SequencerID.Load(); cid == nil || *cid != *seqID {
				continue
			}
			visited++
			if got := bidCommitmentOf(c); got != nil && !bytes.Equal(got, want) {
				return true, "the chain published milestones committing to different bids in the previous slot"
			}
			queue = append(queue, c)
		}
	}
	return false, ""
}

// bidCommitmentOf is the bid commitment on the milestone's sequencer output, nil when unknown.
func bidCommitmentOf(ms *vertex.WrappedTx) []byte {
	tx := ms.GetTransaction()
	if tx == nil {
		return nil
	}
	c, err := ledger.SeqBidCommitment(tx.SequencerOutput().Output)
	if err != nil {
		return nil
	}
	return c
}

// The late-arrival policy, from the shared part's activation slot: a milestone of the previous slot
// that reached this node much later than its timestamp, more than the slot's own milestones usually
// do, was withheld. Held by fewer than half of the slot's branches, it lets the branches holding it
// count their issuers' weight on content the others hold below half (kb/shared_coverage.md), and the
// first move passes them over. The threshold is the previous slot's median lateness plus lateMADFactor
// median absolute deviations, never below lateMinTicks: a slow network, or a node that has just
// restarted and sees everything late, raises it for every milestone alike.
const (
	lateMinTicks   = 4
	lateMADFactor  = 6
	lateMinSamples = 20
	lateMaxPerSlot = 4096
)

// lateBranches returns, for the branches of one slot, those holding a late milestone of the previous
// slot that fewer than half of them hold, with the reason.
func lateBranches(branches []*vertex.WrappedTx) map[*vertex.WrappedTx]string {
	if len(branches) < 2 {
		return nil
	}
	held := make(map[*vertex.WrappedTx][]*vertex.WrappedTx)
	for _, br := range branches {
		for ms := range prevSlotMilestones(br) {
			held[ms] = append(held[ms], br)
		}
	}
	tick := float64(ledger.TickDuration())
	lateness := make(map[*vertex.WrappedTx]float64, len(held))
	for ms := range held {
		if seen, ok := ms.FirstSeen(); ok {
			lateness[ms] = float64(seen.Sub(ledger.ClockTime(ms.Timestamp()))) / tick
		}
	}
	if len(lateness) < lateMinSamples {
		return nil
	}
	sample := make([]float64, 0, len(lateness))
	for _, l := range lateness {
		sample = append(sample, l)
	}
	median := medianOf(sample)
	for i := range sample {
		sample[i] = max(sample[i]-median, median-sample[i])
	}
	threshold := max(lateMinTicks, median+lateMADFactor*medianOf(sample))

	var ret map[*vertex.WrappedTx]string
	for ms, l := range lateness {
		if l <= threshold || 2*len(held[ms]) >= len(branches) {
			continue
		}
		if ret == nil {
			ret = make(map[*vertex.WrappedTx]string)
		}
		for _, br := range held[ms] {
			ret[br] = fmt.Sprintf("milestone %s arrived %.0f ticks after its timestamp (threshold %.1f), held by %d of %d branches",
				ms.IDShortString(), l, threshold, len(held[ms]), len(branches))
		}
	}
	return ret
}

// prevSlotMilestones are the non-branch sequencer milestones of the slot before the branch's in its
// past cone, reached through sequencer transactions of that slot only, which bounds the walk by the
// slot's milestones whatever its other traffic.
func prevSlotMilestones(br *vertex.WrappedTx) set.Set[*vertex.WrappedTx] {
	prev := br.Slot() - 1
	ret := set.New[*vertex.WrappedTx]()
	visited := set.New[*vertex.WrappedTx]()
	for stack := []*vertex.WrappedTx{br}; len(stack) > 0 && len(visited) < lateMaxPerSlot; {
		v := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if visited.Contains(v) {
			continue
		}
		visited.Insert(v)
		if v != br {
			ret.Insert(v)
		}
		push := func(_ byte, d *vertex.WrappedTx) bool {
			if d != nil && d.Slot() == prev && d.IsSequencerTransaction() && !d.IsBranchTransaction() {
				stack = append(stack, d)
			}
			return true
		}
		v.RUnwrap(vertex.UnwrapOptions{Vertex: func(vx *vertex.Vertex) {
			vx.ForEachInputDependency(push)
			vx.ForEachEndorsement(push)
		}})
	}
	return ret
}

func medianOf(v []float64) float64 {
	slices.Sort(v)
	return v[len(v)/2]
}

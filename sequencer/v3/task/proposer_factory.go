// Factory proposer: reads skeletons from the TransactionSkeletonFactory, inserts tag-along
// and delegation inputs, then proposes the result.
//
// The factory runs as a persistent goroutine at the sequencer level, continuously producing
// skeletons with non-decreasing coverage. The factory proposer drains the factory output,
// keeping the best skeleton. It computes the effective timestamp from the skeleton's lower
// bound and the target, inserts inputs, and finalizes the proposal.
//
// Timestamp logic:
//   - lowerBound = skeleton.TimestampLowerBound() (after inputs are inserted)
//   - effectiveTs = max(targetTs, lowerBound)
//   - both must be on the same slot; if not, the skeleton is discarded

package task

import (
	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/sequencer/v3/factory"
)

const TraceTagFactoryProposer = "propose-f0"

// tryFactoryProposal drains the best skeleton from the factory and builds a proposal.
// Returns nil if no usable skeleton is available.
func (t *taskData) tryFactoryProposal() *finalProposal {
	f := t.SkeletonFactory()
	if f == nil {
		return nil
	}

	// drain all available skeletons from factory, keep the best one, ranked as the factory posts them
	var bestSkeleton *attacher.IncrementalAttacher
	var bestValue uint64
	var bestBranch *vertex.WrappedTx
	ownLatest := t.OwnLatestMilestoneOutput().VID
	own := t.OwnMilestoneOutputsInMemDAGAscending()
	// The factory extends the newest of own, the filters below judge by ownLatest: when they differ, every
	// skeleton of the factory's head can be dropped as superseded for the rest of the slot.
	if ownLatest != nil {
		if ownLatest.IsBad() {
			t.slotData.Count("ownLatestBad")
		}
		if len(own) > 0 && own[len(own)-1].VID != ownLatest {
			t.slotData.Count("headMismatch")
		}
	}

	for {
		select {
		case sk, ok := <-f.OutCh():
			if !ok {
				goto done
			}
			t.slotData.Count("drained")
			// A skeleton of another slot is dropped before the comparison: one left in the channel
			// from the previous slot extends milestones of that slot's middle and outweighs every
			// first-move pair of this one, which it would then discard.
			if reason := dropReason(sk.IncrementalAttacher, ownLatest, own, t.targetTs); reason != "" {
				t.slotData.Count(reason)
				sk.Close()
				continue
			}
			if factory.RanksAtLeast(t, sk.Value, sk.Branch, bestValue, bestBranch) {
				if bestSkeleton != nil {
					bestSkeleton.Close()
				}
				bestSkeleton = sk.IncrementalAttacher
				bestValue, bestBranch = sk.Value, sk.Branch
			} else {
				sk.Close()
			}

		case <-t.ctx.Done():
			// target deadline reached — use what we have
			goto done

		default:
			// no more skeletons available right now
			goto done
		}
	}

done:
	if bestSkeleton == nil {
		t.Tracef(TraceTagFactoryProposer, "no skeleton available for %s", t.targetTs.String())
		return nil
	}

	if !bestSkeleton.Completed() {
		t.slotData.Count("skelNotSolid")
		bestSkeleton.Close()
		return nil
	}

	// compute the effective timestamp: max(targetTs, skeleton lower bound)
	lowerBound := bestSkeleton.TimestampLowerBound()
	effectiveTs := base.MaximumTime(t.targetTs, lowerBound)

	t.Tracef(TraceTagFactoryProposer, "skeleton %s, value=%d, endorsements=%d, lowerBound=%s, effectiveTs=%s",
		bestSkeleton.Name(), bestValue, len(bestSkeleton.Endorsing()), lowerBound.String(), effectiveTs.String())

	prop, err := t.newProposalWithTimestamp(bestSkeleton, effectiveTs)
	if err != nil {
		t.slotData.Count("proposalErr")
		t.Tracef(TraceTagFactoryProposer, "failed to create proposal: %v", err)
		return nil
	}

	// Insert tag-along and delegation inputs, except in the pre-branch consolidation zone, where
	// the ledger allows none, and in the first milestone of the slot: the first move only chooses
	// the lineage, as the best extend-endorse pair, and goes out as soon as it may.
	firstMove := ownLatest == nil || ownLatest.Slot() != t.targetTs.Slot || ownLatest.IsBranchTransaction()
	if !firstMove && !ledger.L(effectiveTs.Slot).IsPreBranchConsolidationTimestamp(effectiveTs) {
		prop.insertInputs()
	}

	// after inserting inputs, recompute the lower bound — new inputs may push it forward
	newLowerBound := prop.TimestampLowerBound()
	if newLowerBound.Slot != effectiveTs.Slot {
		t.slotData.Count("lowerBoundSlot")
		t.Tracef(TraceTagFactoryProposer, "after inputs: lower bound slot %d != effective slot %d, discarding",
			newLowerBound.Slot, effectiveTs.Slot)
		prop.Close()
		return nil
	}

	// from library upgrade 7 nothing but a branch is stamped after the last non-branch tick: a skeleton
	// whose lower bound lands there would make a milestone the ledger refuses
	if newLowerBound.Tick > ledger.L(newLowerBound.Slot).LastNonBranchTick() || effectiveTs.Tick > ledger.L(effectiveTs.Slot).LastNonBranchTick() {
		t.slotData.Count("lowerBoundQuiet")
		prop.Close()
		return nil
	}

	// update effective timestamp if inputs pushed the lower bound forward
	if newLowerBound.After(effectiveTs) {
		effectiveTs = newLowerBound
		prop.SeqTxBuilder.SetTimestamp(effectiveTs)
	}

	// store effective timestamp on the proposal so finalize() uses it
	prop.effectiveTs = effectiveTs

	if !prop.Completed() {
		prop.Close()
		return nil
	}

	fp, err := prop.finalize("factory")
	if err != nil {
		t.slotData.Count("finalizeFail")
		t.logFinalizeFailure("tryFactoryProposal-"+t.Name, err)
		return nil
	}
	return fp
}

// dropReason names the filter a drained skeleton fails, or is empty when it may be proposed.
func dropReason(sk *attacher.IncrementalAttacher, ownLatest *vertex.WrappedTx, own []vertex.WrappedOutput, targetTs base.LedgerTime) string {
	switch {
	case outsideTargetSlot(sk, targetTs.Slot):
		return "dropSlot"
	case extendsSupersededOwnMilestone(sk, ownLatest, targetTs.Slot):
		return "dropSuperseded"
	case forksOwnChain(sk, own, targetTs.Slot):
		return "dropFork"
	case reanchorsInPreBranchZone(sk, targetTs):
		return "dropPreBranch"
	}
	return ""
}

// outsideTargetSlot tells whether a skeleton cannot make a milestone of the target slot: its
// timestamp lower bound is in another slot, or it endorses a transaction of another slot, which
// the ledger refuses. A skeleton built for the previous slot can extend an output of this one and
// pass the first check.
func outsideTargetSlot(sk *attacher.IncrementalAttacher, targetSlot uint32) bool {
	if sk.TimestampLowerBound().Slot != targetSlot {
		return true
	}
	for _, e := range sk.Endorsing() {
		if e.Slot() != targetSlot {
			return true
		}
	}
	return false
}

// extendsSupersededOwnMilestone tells whether a skeleton extends an own milestone of the target
// slot which a newer own milestone has already extended. Skeletons wait in the factory's output
// channel, and one built on the previous head can still be the heaviest: taking it gives that
// head a second successor, a fork of the own chain which makes the two branches of it conflict
// in every past cone holding both. Extending an own output of an earlier slot is left alone:
// that is how the sequencer re-anchors when it moves to another lineage.
//
// An own milestone of the slot is superseded only when the latest own milestone descends from it.
// One left behind when the chain moved to another lineage has no successor: the others may have
// joined the lineage it is on through it, as they do with the first milestone on a winning branch,
// and extending it is how the chain returns there.
func extendsSupersededOwnMilestone(sk *attacher.IncrementalAttacher, ownLatest *vertex.WrappedTx, targetSlot uint32) bool {
	if ownLatest == nil {
		return false
	}
	ext := sk.Extending().VID
	if ext == nil || ext == ownLatest || ext.Slot() != targetSlot {
		return false
	}
	// walk the own chain back from the latest milestone while it stays in the target slot
	for v := ownLatest; v.Slot() == targetSlot; {
		pred := v.SequencerPredecessor(func(base.TransactionID) *vertex.WrappedTx { return nil })
		if pred == nil {
			// the chain cannot be followed: keep the safe answer
			return true
		}
		if pred == ext {
			return true
		}
		v = pred
	}
	return false
}

// forksOwnChain tells whether a skeleton extends an own output of an earlier slot which an own
// milestone of the target slot has already spent on the same lineage (the same baseline branch). A
// factory round seeded before the slot's first milestone was registered still holds skeletons on the
// output that milestone spent, and the heaviest of them can win the drain: taking it gives the output a
// second successor on the lineage the others build on through the first one, and every later milestone
// on the new side conflicts with their work. Spending the output again to move to another lineage, the
// re-anchor, is left alone.
func forksOwnChain(sk *attacher.IncrementalAttacher, own []vertex.WrappedOutput, targetSlot uint32) bool {
	ext := sk.Extending().VID
	baseline := sk.BaselineBranch()
	if ext == nil || ext.Slot() >= targetSlot || baseline == nil {
		return false
	}
	for _, o := range own {
		if o.VID.Slot() != targetSlot {
			continue
		}
		pred := o.VID.SequencerPredecessor(func(base.TransactionID) *vertex.WrappedTx { return nil })
		if pred == nil || pred.ID() != ext.ID() {
			continue
		}
		if bl, ok := o.VID.BaselineBranch(); ok && bl == *baseline {
			return true
		}
	}
	return false
}

// reanchorsInPreBranchZone tells whether a skeleton extends an own output of an earlier slot at
// a target where the ledger requires a chain predecessor of the same slot (the pre-branch
// consolidation zone, from library upgrade 2 on): such a milestone would be refused.
func reanchorsInPreBranchZone(sk *attacher.IncrementalAttacher, targetTs base.LedgerTime) bool {
	if !ledger.L(targetTs.Slot).RequiresSameSlotChainPredecessor(targetTs) {
		return false
	}
	ext := sk.Extending().VID
	return ext == nil || ext.Slot() != targetTs.Slot
}

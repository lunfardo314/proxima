package factory

import (
	"context"
	"errors"
	"sort"
	"sync"

	"github.com/lunfardo314/proxima/global"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
)

const (
	TraceTagFirstMove = "factory_firstMove"
	// MaxFirstMovePairs bounds the pairs attached in one first-move round. It covers today's
	// branches per slot times the three kinds of extension with room to spare.
	MaxFirstMovePairs = 48
)

type extendEndorsePair struct {
	extend vertex.WrappedOutput
	// older extensions, tried in order when the attacher refuses the one before: a pair abandons
	// only the own milestones that conflict with the endorsed lineage
	older   []vertex.WrappedOutput
	endorse *vertex.WrappedTx
	// the pair's baseline when it is a branch of the slot, nil otherwise
	branch *vertex.WrappedTx
}

// firstMovePending tells whether the sequencer has no non-branch milestone in the target slot yet.
// Its next milestone is then the first move of the slot, the one that chooses the lineage.
func (f *Factory) firstMovePending(slot uint32) bool {
	ms := f.GetLatestMilestone(f.SequencerID())
	return ms == nil || ms.Slot() < slot || (ms.Slot() == slot && ms.IsBranchTransaction())
}

// searchFirstMove attaches every extend-endorse pair not tried yet in the slot and posts each
// one at least as good as the best so far, so that the first milestone is the best pair found
// by the time it is built, not the first one: on the branch of the slot ranking first, then by
// value (RanksAtLeast). Pairs are attached in parallel, those on the preferred branches first. A
// pair whose past cone is not solid yet is left for the next round, as are the pairs of branches
// arriving later. The first move of the post-branch zone, kb/sequencer_search.md.
func (f *Factory) searchFirstMove(roundCtx context.Context, slot uint32) {
	syntheticTs := base.T(slot, base.MaxTickValue)
	pairs := f.firstMovePairs(slot, syntheticTs)
	f.Tracef(TraceTagFirstMove, "slot %d: %d pairs to attach", slot, len(pairs))

	var mutex sync.Mutex // guards checkedCombinations and posting
	var wg sync.WaitGroup
	workers := make(chan struct{}, NumImprovementWorkers)

	for _, p := range pairs {
		if roundCtx.Err() != nil {
			break
		}
		workers <- struct{}{}
		wg.Add(1)
		go func() {
			defer global.ReportPanic(f.Log())
			defer func() {
				<-workers
				wg.Done()
			}()
			var endorse []*vertex.WrappedTx
			if p.endorse != nil {
				endorse = append(endorse, p.endorse)
			}
			var a *attacher.IncrementalAttacher
			for i, ext := range append([]vertex.WrappedOutput{p.extend}, p.older...) {
				var err error
				if a, err = attacher.NewIncrementalAttacher("factory-first", f, syntheticTs, ext, endorse...); err == nil {
					if i < len(p.older) {
						f.counters.Inc("firstKeptOwn")
					}
					p.extend = ext
					break
				}
				// conflict or no baseline: rejected for the whole slot
				mutex.Lock()
				f.checkedCombinations.markChecked(ext, nil, p.endorse)
				mutex.Unlock()
				f.counters.Inc("firstPairErr")
			}
			if a == nil {
				return
			}
			defer a.Close()
			if !a.Completed() {
				f.counters.Inc("firstPairNotSolid")
				// not solid yet: may become solid within the slot, retried next round
				return
			}
			value := RankValue(f, a, syntheticTs)

			mutex.Lock()
			defer mutex.Unlock()
			f.checkedCombinations.markChecked(p.extend, nil, p.endorse)
			if len(p.older) > 0 {
				// the chain is planned under its last extension: resolved, it is not planned again
				f.checkedCombinations.markChecked(p.older[len(p.older)-1], nil, p.endorse)
			}
			posted := f.tryPostSkeleton(roundCtx, slot, a, value, p.branch, true)
			endorsed := "none"
			if p.endorse != nil {
				endorsed = p.endorse.IDShortString()
			}
			f.Tracef(TraceTagFirstMove, "FIRSTMOVE slot %d extend %s endorse %s value %d posted %v",
				slot, p.extend.IDStringShort(), endorsed, value, posted)
		}()
	}
	wg.Wait()
}

// firstMovePairs lists the pairs not tried yet in the slot, ordered by the rank of their baseline
// among the branches of the slot (BranchPreferred; a baseline of an earlier slot last), endorse
// candidates in their coverage-descending order within it. For each candidate, the extensions are
// the own outputs the own past cone offers as the chain predecessor: the chain head, the newest own
// milestone the candidate's past cone references, and the own chain output committed in the
// candidate's baseline branch, tried after the own milestones of the previous slot that follow it.
// Staying on the own branch of the slot, extending it with no endorsement, is one more option of
// the same space. The incremental attacher decides which of them are valid.
func (f *Factory) firstMovePairs(slot uint32, syntheticTs base.LedgerTime) []extendEndorsePair {
	candidates := f.Backlog().CandidatesToEndorseSorted(syntheticTs)
	own := f.OwnMilestoneOutputsInMemDAGAscending()

	// a head of a later slot (the own branch of the next slot) cannot be extended by a
	// milestone of this one
	var head *vertex.WrappedOutput
	if len(own) > 0 && own[len(own)-1].Timestamp().Slot <= slot {
		head = &own[len(own)-1]
	}

	var extra []*vertex.WrappedTx
	if head != nil {
		extra = append(extra, head.VID)
	}
	order, branchOf, rankOf, settled := f.branchOrder(slot, candidates, extra...)
	if len(order) > 0 {
		f.setPreferredBranch(slot, order[0], len(order), settled)
	}

	ret := make([]extendEndorsePair, 0)
	planned := make(map[combinationKey]struct{})
	// a pair is planned under its last extension: for a chain of extensions, the committed own output
	add := func(extend vertex.WrappedOutput, endorse *vertex.WrappedTx, older ...vertex.WrappedOutput) {
		last := extend
		if len(older) > 0 {
			last = older[len(older)-1]
		}
		key := combinationHash(last, nil, endorse)
		if _, already := planned[key]; already || f.checkedCombinations.isChecked(last, nil, endorse) {
			return
		}
		planned[key] = struct{}{}
		br := branchOf(extend.VID)
		if endorse != nil {
			br = branchOf(endorse)
		}
		ret = append(ret, extendEndorsePair{extend: extend, older: older, endorse: endorse, branch: br})
	}

	if head != nil && head.VID.IsBranchTransaction() && head.Timestamp().Slot == slot {
		add(*head, nil)
	}
	// the branches among the candidates, to read a milestone's baseline from
	candidateBranches := make(map[base.TransactionID]*vertex.WrappedTx)
	branches := make([]*vertex.WrappedTx, 0)
	for _, c := range candidates {
		if c.IsBranchTransaction() {
			candidateBranches[c.ID()] = c
			branches = append(branches, c)
		}
	}
	passOver := f.passOverPolicy(branches)
	for _, endorse := range candidates {
		if len(ret) >= MaxFirstMovePairs {
			break
		}
		// the branch policy (branch_policy.go): a branch judged built on content held back from the
		// others is passed over, and so is a milestone built on one
		br := endorse
		if !endorse.IsBranchTransaction() {
			if id, ok := endorse.BaselineBranch(); ok {
				if v, found := candidateBranches[id]; found {
					br = v
				}
			}
		}
		if passOver(br) {
			continue
		}
		if head != nil {
			add(*head, endorse)
		}
		if committed, ok := f.committedOwnOutput(endorse); ok {
			// Falling back to the committed output abandons every later own milestone, and peers may
			// already hold one: the own chain then forks against it and every line holding it conflicts
			// with the own one. So the own milestones of the previous slot after the committed output
			// are tried first, newest first, and the committed output only when all are refused.
			chain := extensionChain(own, head, committed, slot, func(o vertex.WrappedOutput) bool {
				return f.checkedCombinations.isChecked(o, nil, endorse)
			})
			add(chain[0], endorse, chain[1:]...)
		}
		if extend, ok := newestOwnInPastCone(own, endorse); ok {
			add(extend, endorse)
		}
	}
	sort.SliceStable(ret, func(i, j int) bool { return rankOf(ret[i].branch) < rankOf(ret[j].branch) })
	if len(ret) > MaxFirstMovePairs {
		ret = ret[:MaxFirstMovePairs]
	}
	return ret
}

// extensionChain lists the extensions a first move of slot tries in order with one endorsement: the
// own non-branch milestones of the previous slot after the committed own output, newest first, the
// head and those already refused left out, then the committed output.
func extensionChain(ownAscending []vertex.WrappedOutput, head *vertex.WrappedOutput, committed vertex.WrappedOutput,
	slot uint32, refused func(vertex.WrappedOutput) bool) []vertex.WrappedOutput {
	var ret []vertex.WrappedOutput
	for i := len(ownAscending) - 1; i >= 0; i-- {
		o := ownAscending[i]
		if o.Slot()+1 == slot && !o.VID.IsBranchTransaction() && o.Timestamp().After(committed.Timestamp()) &&
			(head == nil || o.VID != head.VID) && !refused(o) {
			ret = append(ret, o)
		}
	}
	return append(ret, committed)
}

// branchOrder ranks the branches of the slot the candidates and the extra milestones are on
// (BranchPreferred) and sorts the candidates by the rank of their baseline, a baseline that is not a
// branch of the slot last, keeping their order within. It returns the branches in their order, the
// branch of a milestone (SlotBranchOf, memoized), the rank of a branch, and whether every branch is
// scored yet: an unscored branch ranks last until it is. Before library upgrade 9 there is no order.
func (f *Factory) branchOrder(slot uint32, candidates []*vertex.WrappedTx, extra ...*vertex.WrappedTx) (
	order []*vertex.WrappedTx, branchOf func(*vertex.WrappedTx) *vertex.WrappedTx, rankOf func(*vertex.WrappedTx) int, settled bool) {
	branches := make(map[*vertex.WrappedTx]*vertex.WrappedTx)
	branchOf = func(vid *vertex.WrappedTx) *vertex.WrappedTx {
		if br, done := branches[vid]; done {
			return br
		}
		br := SlotBranchOf(f, vid, slot)
		branches[vid] = br
		return br
	}
	rankOf = func(br *vertex.WrappedTx) int {
		for i, b := range order {
			if b == br {
				return i
			}
		}
		return len(order)
	}
	settled = true
	for _, c := range append(append([]*vertex.WrappedTx{}, candidates...), extra...) {
		if br := branchOf(c); br != nil && rankOf(br) == len(order) {
			order = append(order, br)
			if f.RankByScore(slot) && br.GetScoreP() == nil {
				settled = false
			}
		}
	}
	sort.SliceStable(order, func(i, j int) bool { return BranchPreferred(f, order[i], order[j]) })
	sort.SliceStable(candidates, func(i, j int) bool { return rankOf(branchOf(candidates[i])) < rankOf(branchOf(candidates[j])) })
	return
}

// committedOwnOutput returns the own chain output committed in the baseline branch of the
// candidate, attached with its output so that the incremental attacher, which does not pull,
// can complete with it. Read once per branch and target slot.
func (f *Factory) committedOwnOutput(endorse *vertex.WrappedTx) (vertex.WrappedOutput, bool) {
	branchID, ok := endorse.BaselineBranch()
	if !ok {
		return vertex.WrappedOutput{}, false
	}
	if wOut, already := f.committedOwn[branchID]; already {
		return wOut, wOut.VID != nil
	}
	seqOut, err := f.Branches().GetChainOutputFromBranch(branchID, f.SequencerID())
	if errors.Is(err, multistate.ErrNotFound) {
		f.committedOwn[branchID] = vertex.WrappedOutput{}
		return vertex.WrappedOutput{}, false
	}
	f.AssertNoError(err)
	wOut := attacher.AttachOutputWithID(*seqOut, f, attacher.WithInvokedBy(TraceTagFirstMove))
	f.AddOwnMilestone(wOut.VID)
	f.committedOwn[branchID] = wOut
	return wOut, true
}

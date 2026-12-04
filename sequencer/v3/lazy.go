package v3

import (
	"time"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/sequencer/v3/factory"
)

// Quiet sequencers of library upgrade 9 (kb/library_upgrade9.md). In slot t a sequencer is quiet when
// it has no tag-along or delegation request waiting at its first move, whatever its draws. It issues
// the entry, its first move, which brings its capital into the slot, and one vote: its closing
// milestone of the pre-branch zone when it branches, otherwise a milestone in the zone (by tick 102
// below the minimum of upgrade 7, which keeps it out of the zone). A quiet sequencer eligible for the
// next slot adds the final milestone and its branch as any branching sequencer does. It turns into a
// full sequencer for the rest of the slot when a tag-along arrives, when its entry is on a branch the
// slot does not prefer (several branches tied, the lottery deciding), or when its entry is not in the
// past cone of the leading milestones by the time the zone opens. Quietness does not depend on the
// draws, so the pattern shows nothing about eligibility before the end of the slot, and nothing
// declares it. sequencer.never_lazy keeps a sequencer full in every slot.

// lazyState is the quiet mode in one slot; owned by the sequencer loop goroutine.
type lazyState struct {
	slot      uint32
	decided   bool
	on        bool
	entryDone bool
	entryTime time.Time
	checked   bool
	voteDone  bool
	reverted  bool
}

// lazyStep is what the quiet mode lets the pulse do.
type lazyStep int

const (
	lazyPulse lazyStep = iota // not quiet, or reverted: the pulse as always
	lazyHold                  // quiet: no milestone now
	lazyVote                  // quiet: the vote goes out now
)

// lazyLeadersChecked is how many of the heaviest peer milestones are searched for the entry.
const lazyLeadersChecked = 3

// resetLazy starts the quiet mode's bookkeeping of a new slot.
func (seq *Sequencer) resetLazy(slot uint32) {
	seq.lazy = lazyState{slot: slot}
}

// decideLazy decides, at the slot's first pulse, whether the sequencer is quiet in the slot: from
// library upgrade 9 on, with nothing waiting, unless never_lazy is set.
func (seq *Sequencer) decideLazy(slot uint32) bool {
	return !seq.config.NeverLazy && ledger.L(slot).HasUpgrade9() && seq.backlog.NumOutputsInBuffer() == 0
}

// lazyStepAt is what the quiet mode lets the pulse do at nowTs, after the first pulse of the slot. A
// branching sequencer is held until the pre-branch zone, where its closing milestone is its vote and
// the pulses no longer run; one that does not branch votes through the pulse.
func (seq *Sequencer) lazyStepAt(nowTs base.LedgerTime) lazyStep {
	l := &seq.lazy
	if !l.on || l.reverted || !l.entryDone {
		return lazyPulse
	}
	lib := ledger.L(nowTs.Slot)
	if seq.backlog.ArrivedOutputsSince(l.entryTime) {
		seq.revertLazy("a tag-along arrived")
		return lazyPulse
	}
	if !seq.entryOnPreferredBranch() {
		// the slot's branches are settled against the entry's: the full sequencer's next moves take
		// it onto the preferred line, which a held quiet sequencer would never reach
		seq.revertLazy("the entry is on a branch the slot does not prefer")
		return lazyPulse
	}
	zoneStart := base.MaxTickValue + 1 - lib.PreBranchConsolidationTicks
	pace := lib.TransactionPaceSequencer
	voteTick := zoneStart
	if seq.belowMinBalance(nowTs.Slot) {
		// kept out of the zone: the vote goes out before it, with time for the pace
		voteTick = zoneStart - 2*pace
	}
	if !l.checked && nowTs.Tick+pace >= voteTick {
		l.checked = true
		if !seq.entryTakenIn() {
			seq.revertLazy("the entry is not in the leading milestones' past cone")
			return lazyPulse
		}
	}
	if !l.voteDone && nowTs.Tick >= voteTick && seq.noBranchMode() {
		return lazyVote
	}
	return lazyHold
}

// revertLazy turns the sequencer into a full one for the rest of the slot.
func (seq *Sequencer) revertLazy(reason string) {
	seq.lazy.reverted = true
	seq.slotData.Count("quietReverted")
	seq.Tracef(TraceTagSeqPolicy, "quiet mode reverted in slot %d: %s", seq.lazy.slot, reason)
}

// entryOnPreferredBranch tells whether the own latest milestone, the entry, is built on the branch of
// its slot this node prefers (factory.BranchPreferred, the lottery deciding ties, the order the first
// move follows), among the branches the latest milestones of the sequencers are on. True when it
// cannot tell.
func (seq *Sequencer) entryOnPreferredBranch() bool {
	entry := seq.GetLatestMilestone(seq.sequencerID)
	if entry == nil {
		return true
	}
	own, ok := entry.BaselineBranch()
	if !ok {
		return true
	}
	var best *vertex.WrappedTx
	seen := make(map[base.TransactionID]struct{})
	for _, m := range seq.LatestMilestonesDescending() {
		id, ok := m.BaselineBranch()
		if !ok || id.Slot() != own.Slot() {
			continue
		}
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		vid := attacher.AttachTxID(id, seq, attacher.WithInvokedBy("entryOnPreferredBranch"))
		if best == nil || factory.BranchPreferred(seq, vid, best) {
			best = vid
		}
	}
	return best == nil || best.ID() == own
}

// entryTakenIn tells whether the own latest milestone, the entry, is in the past cone of one of the
// heaviest milestones of the other sequencers.
func (seq *Sequencer) entryTakenIn() bool {
	entry := seq.GetLatestMilestone(seq.sequencerID)
	if entry == nil {
		return false
	}
	ownSeqID := seq.SequencerID()
	peers := seq.LatestMilestonesDescending(func(seqID base.ChainID, _ *vertex.WrappedTx) bool {
		return seqID != ownSeqID
	})
	for i, m := range peers {
		if i >= lazyLeadersChecked {
			break
		}
		if m == entry || m.PastConeReferences(entry) {
			return true
		}
	}
	return false
}

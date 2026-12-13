package task

import (
	"sort"
	"time"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
)

const TraceTagZoneProposer = "propose-zone"

// tryZoneProposal builds a pre-branch zone milestone directly: it extends the own latest milestone and
// endorses peers' milestones of the slot, skipping those already in its past cone or conflicting with
// it. The zone milestone consumes nothing but its chain predecessor, so this is all it can fold in. It
// does not depend on the factory, whose skeletons late in the slot often extend an own milestone
// already superseded: sequencers whose final milestones see the same peers then hold the same past
// cone, and their branches tie (kb/library_upgrade7.md).
//
// Late in the slot the heaviest milestones hold nearly the same past cone, so endorsing them in order
// fills the endorsement limit with near-duplicates and leaves out every chain none of them folded in.
// What such a chain adds is chiefly its own chain output, consumed from the baseline state by its
// first milestone of the slot. So one heaviest milestone is endorsed first, for what the network
// holds in common, then the chains not yet in the past cone, heaviest output first, then the rest by
// weight. A chain whose latest milestone is refused, as when it forks and its later line carries a
// lineage that lost the branch race, is taken by its first milestone of the slot.
//
// In a split slot the own line can sit on the side that leads on coverage but trails on score, built
// on left-out milestones of the previous slot, and every candidate of the other side conflicts with it.
// So when the candidate leading on score is on another side and ahead, and conflicts with the own latest, the milestone
// extends the own first milestone of the slot instead, which sits on the baseline state, if that one
// takes the leader: the re-anchor of the sequencers leading on score. Not when a peer already holds
// the own latest: the re-anchor would then fork the own chain, and the side that loses the next branch
// race loses the slot for every sequencer on it.
func (t *taskData) tryZoneProposal() *finalProposal {
	lib := ledger.L(t.targetTs.Slot)
	if !lib.IsPreBranchConsolidationTimestamp(t.targetTs) {
		return nil
	}
	extend := t.OwnLatestMilestoneOutput()
	if !t.zoneExtendable(extend) {
		return nil
	}
	a := t.newZoneAttacher(extend)
	if a == nil {
		return nil
	}
	// endorsements stop two ticks before the build deadline, leaving finalize (coverage, the
	// transaction) the time it needs: on a network of many peers the endorsements alone can fill
	// the final's build window, and the coverage of a final's past cone can take well over a tick
	stopAt, bounded := t.ctx.Deadline()
	stopAt = stopAt.Add(-2 * ledger.TickDuration())
	full := func() bool {
		if uint64(len(a.Endorsing())) >= lib.MaxNumberOfEndorsements {
			return true
		}
		if bounded && time.Now().After(stopAt) {
			t.slotData.Count("zoneEndorseCut")
			return true
		}
		return false
	}
	insert := func(peer *vertex.WrappedTx) bool { return t.zoneInsert(a, peer) }
	candidates := t.Backlog().CandidatesToEndorseSorted(t.targetTs)

	for _, peer := range candidates {
		if full() || insert(peer) {
			break
		}
	}

	var leader *vertex.WrappedTx
	for _, c := range candidates {
		if leader == nil || vertex.IsPreferredMilestoneByScore(c, leader) {
			leader = c
		}
	}
	if leader != nil && !full() && t.otherSideLeads(leader, extend.VID) && !folded(a, extend.VID, []*vertex.WrappedTx{leader}) && !insert(leader) {
		if t.heldByPeer(extend.VID) {
			// the re-anchor would fork the own chain against a milestone peers already hold: whichever
			// side loses, it takes the slot of every sequencer on it, so the own line stays where it is
			t.slotData.Count("zoneReanchorHeld")
		} else if first := t.ownFirstMilestoneOfSlot(); first.VID != nil && first.VID != extend.VID && t.zoneExtendable(first) {
			if re := t.newZoneAttacher(first); re != nil {
				if t.zoneInsert(re, leader) {
					t.slotData.Count("zoneReanchor")
					a.Close()
					a, extend = re, first
				} else {
					re.Close()
				}
			}
		}
	}

	type chainLine struct {
		line   []*vertex.WrappedTx // latest first
		weight uint64
	}
	var outside []chainLine
	for _, peer := range candidates {
		if line := slotLine(peer, t.targetTs.Slot); !folded(a, extend.VID, line) {
			outside = append(outside, chainLine{line: line, weight: sequencerOutputCoverage(peer, t.targetTs)})
		}
	}
	sort.SliceStable(outside, func(i, j int) bool { return outside[i].weight > outside[j].weight })
	for _, c := range outside {
		if full() {
			break
		}
		if folded(a, extend.VID, c.line) {
			continue // folded in by a milestone endorsed in this loop
		}
		// the latest milestone, else the first of the slot: a later one refused usually carries what got
		// the latest refused, and every try is a conflict check over the past cone
		switch first := c.line[len(c.line)-1]; {
		case insert(c.line[0]):
			t.slotData.Count("zoneOutsideChain")
		case first != c.line[0] && insert(first):
			t.slotData.Count("zoneOutsideChain")
			t.slotData.Count("zoneOutsideChainEarlier")
		default:
			t.slotData.Count("zoneOutsideRefused")
		}
	}

	for _, peer := range candidates {
		if full() {
			break
		}
		insert(peer)
	}

	if len(a.Endorsing()) == 0 || !a.Completed() {
		a.Close()
		return nil
	}
	prop, err := t.newProposal(a)
	if err != nil {
		t.Tracef(TraceTagZoneProposer, "tryZoneProposal %s: can't create proposal: '%v'", t.Name, err)
		return nil
	}
	fp, err := prop.finalize("zone")
	if err != nil {
		t.logFinalizeFailure("tryZoneProposal-"+t.Name, err)
		return nil
	}
	return fp
}

// slotLine is a milestone and its chain predecessors of the same slot, latest first. The line stops
// at a branch or a vertex without a baseline, neither of which a zone milestone can endorse.
func slotLine(vid *vertex.WrappedTx, slot uint32) []*vertex.WrappedTx {
	ret := []*vertex.WrappedTx{vid}
	noReattach := func(base.TransactionID) *vertex.WrappedTx { return nil }
	for pred := vid.SequencerPredecessor(noReattach); pred != nil && pred.Slot() == slot && !pred.IsBranchTransaction(); pred = pred.SequencerPredecessor(noReattach) {
		if _, ok := pred.BaselineBranch(); !ok {
			break
		}
		ret = append(ret, pred)
	}
	return ret
}

// folded tells whether the attacher's past cone holds a milestone of the line: then the chain's
// output from the baseline state is already consumed in it.
func folded(a *attacher.IncrementalAttacher, extended *vertex.WrappedTx, line []*vertex.WrappedTx) bool {
	holders := append([]*vertex.WrappedTx{extended}, a.Endorsing()...)
	for _, m := range line {
		for _, h := range holders {
			if h == m || h.PastConeReferences(m) {
				return true
			}
		}
	}
	return false
}

// sequencerOutputCoverage is the coverage of a milestone's sequencer output: about what its chain
// adds to a past cone that does not hold it yet.
func sequencerOutputCoverage(vid *vertex.WrappedTx, ts base.LedgerTime) uint64 {
	wOut := vid.SequencerWrappedOutput()
	o := wOut.Output()
	if o == nil {
		return 0
	}
	return ledger.Coverage(o, wOut.DecodeID(), ts)
}

// otherSideLeads tells whether, in a slot ranked by score, the peer's milestone is on another side of
// a split slot and ahead there: it has a higher score than the own one, while the own one carries more
// value that only the classical coverage counts (left-out milestones of the previous slot), by over a
// thousandth of its coverage. Coverage and score stored on two vertices of one slot are comparable.
// Elsewhere the zone milestone is built as always.
func (t *taskData) otherSideLeads(peer, own *vertex.WrappedTx) bool {
	if !t.RankByScore(t.targetTs.Slot) {
		return false
	}
	ps, os := peer.GetScoreP(), own.GetScoreP()
	if ps == nil || os == nil || *ps <= *os {
		return false
	}
	pc, oc := peer.GetLedgerCoverage(), own.GetLedgerCoverage()
	return oc > *os && oc-*os > pc-min(pc, *ps)+oc/1000
}

// heldByPeer tells whether the latest milestone of another sequencer, in the slot of the own one,
// has the own milestone in its past cone.
func (t *taskData) heldByPeer(own *vertex.WrappedTx) bool {
	ownID := t.SequencerID()
	peers := t.LatestMilestonesDescending(func(seqID base.ChainID, vid *vertex.WrappedTx) bool {
		return seqID != ownID && vid.Slot() == own.Slot()
	})
	for _, m := range peers {
		if m.PastConeReferences(own) {
			return true
		}
	}
	return false
}

// ownFirstMilestoneOfSlot is the earliest own non-branch milestone of the target slot in the memDAG.
func (t *taskData) ownFirstMilestoneOfSlot() vertex.WrappedOutput {
	for _, o := range t.OwnMilestoneOutputsInMemDAGAscending() {
		if o.Slot() == t.targetTs.Slot && !o.VID.IsBranchTransaction() {
			return o
		}
	}
	return vertex.WrappedOutput{}
}

// zoneExtendable tells whether a zone milestone at the target may extend the own output: of the same
// slot and at the sequencer pace, as the ledger requires in the pre-branch zone.
func (t *taskData) zoneExtendable(o vertex.WrappedOutput) bool {
	if o.VID == nil || o.Slot() != t.targetTs.Slot || !ledger.ValidSequencerPace(o.Timestamp(), t.targetTs) {
		return false
	}
	// from library upgrade 9 a zone milestone does not extend the own branch (R1; the bootstrap
	// chain is exempt), so the capital enters the slot where the others can still take it in
	return !(o.VID.IsBranchTransaction() && ledger.L(t.targetTs.Slot).HasUpgrade9() && t.SequencerID() != base.BoostrapSequencerID)
}

func (t *taskData) newZoneAttacher(extend vertex.WrappedOutput) *attacher.IncrementalAttacher {
	a, err := attacher.NewIncrementalAttacher(t.Name, t.environment, t.targetTs, extend)
	if err != nil {
		t.Tracef(TraceTagZoneProposer, "tryZoneProposal %s: can't create attacher: '%v'", t.Name, err)
		return nil
	}
	return a
}

func (t *taskData) zoneInsert(a *attacher.IncrementalAttacher, peer *vertex.WrappedTx) bool {
	if err := a.InsertEndorsement(peer); err != nil {
		t.Tracef(TraceTagZoneProposer, "tryZoneProposal %s: endorsement %s skipped: %v", t.Name, peer.IDShortString(), err)
		return false
	}
	return true
}

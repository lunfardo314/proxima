package factory

// The branch policy: which branches of a slot the sequencer refuses to build on.
//
// What it is. At its first move of a slot the sequencer chooses the lineage it continues: it endorses
// a branch of the slot, or a milestone built on one (kb/sequencer_search.md). The score ranks the
// candidates (kb/coverage_adjustment.md, kb/shared_coverage.md) and is the same on every node. This
// file holds the one place where the sequencer departs from the score: it passes over a branch it
// judges built on content held back from the others. Everything here is node policy, not a ledger or
// score rule. A branch passed over stays valid and keeps counting for health and the latest reliable
// branch; the sequencer leaves it out of its first move, and at every later move a candidate on it
// ranks by value against the others instead of by the order of the slot's branches (ByBranchOrder).
//
// Why. A sequencer that withholds its milestones and publishes them only when no honest milestone can
// take them in puts in its own branch what no sibling holds. Before the shared score (slot
// attacher.SharedScoreActivationSlot) that content was counted and the withholder's branch won by its
// own capital; from it, private content adds nothing, but a late milestone can still lift public
// content that honest chains hold just below half of the reference coverage over that half, in the
// branches holding it only (kb/shared_coverage.md, "The end of the slot"). The ledger sees timestamps,
// never publication times, so no rule on the past cone can tell a withheld milestone from a slow
// honest one; the policy reads the one trace withholding leaves, the arrival time.
//
// Principles.
//   - Selfish: what reaches this node too late is treated as not seen. The policy does not try to
//     tell a withholder from a slow or badly placed sequencer; whichever it is, the late chain bears
//     the cost, and a sequencer gains by publishing on time from a well-connected place.
//   - Deterministic inputs where the decision allows: the late chain's capital and the supply are read
//     from the milestone and its baseline branch, the same on every node. Only the arrival time is
//     local, which is why this is policy: two nodes can judge one milestone differently, most often
//     when its lateness sits near the bound, and then start the slot on different branches.
//   - D9 of kb/dag_semantics.md: no scan of the ledger state. Each input is a point read on a vertex,
//     a branch record or a milestone's own output.
//   - Decided once per slot and set of branches (updatePassOver) and held for every move of the slot.
//     The first move leaves the branch out. After it, a candidate on the branch ranks by value, not by
//     the order of the slot's branches: from library upgrade 9 the moves after the first follow that
//     order before value, so a branch passed over at the first move but ranked first by score would
//     be taken at the next move. By value the lineage that the sequencers applying the policy join
//     outweighs the branch passed over, while a sequencer whose judgement the others do not share
//     still follows them onto it instead of leaving its chain out of the branch they build. Ranking
//     the branch last outright did that: its chain missed branch after branch.
//
// The two policies, by the slot of the branch:
//   - before the shared score: withheldBranch, library upgrade 7's withholding check
//     (kb/library_upgrade7.md): the chain entered the previous slot from too far back, its final
//     milestone arrived after the slot boundary, or it committed to different bids in the slot;
//   - from it: lateBranches, the late-arrival policy below.
//
// Ground for adaptive strategies. The late-arrival bound is a fixed function of capital (lateBound)
// with a statistical guard (the previous slot's median lateness plus lateMADFactor median absolute
// deviations). A strategy adapted to measured arrival statistics, per chain or per region of the
// slot, would replace lateBound and the guard and keep the rest: the walk of the previous slot's
// milestones, the "held by fewer than half" condition and the single decision point passOverPolicy.

import (
	"bytes"
	"fmt"
	"slices"
	"time"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/set"
)

// updatePassOver decides, over the branches among the candidates, which ones the sequencer passes over
// in the target slot, and keeps the decision for every move of the slot (PassedOver). It is decided
// again only when more branches are known: the decision depends on the set of branches alone, which
// only grows within a slot. Called from the round, before the candidates are ordered.
func (f *Factory) updatePassOver(slot uint32, candidates []*vertex.WrappedTx) {
	branches := make([]*vertex.WrappedTx, 0)
	seen := set.New[*vertex.WrappedTx]()
	for _, c := range candidates {
		if br := f.candidateBranch(c, slot); br != nil && !seen.Contains(br) {
			seen.Insert(br)
			branches = append(branches, br)
		}
	}
	f.passOverMutex.RLock()
	known := f.passOverOver
	f.passOverMutex.RUnlock()
	if len(branches) <= known {
		return
	}
	passOver := f.passOverPolicy(branches)
	decided := make(map[base.TransactionID]struct{})
	for _, br := range branches {
		if passOver(br) {
			decided[br.ID()] = struct{}{}
		}
	}
	f.slotMutex.RLock()
	defer f.slotMutex.RUnlock()
	if slot != f.targetSlot {
		return
	}
	f.passOverMutex.Lock()
	f.passedOver, f.passOverOver = decided, len(branches)
	f.passOverMutex.Unlock()
}

// candidateBranch is the branch of the slot an endorse candidate is on: the candidate itself when it is
// one, its baseline branch otherwise, nil when that is not a branch of the slot in the memDAG. The
// candidates are the latest milestones of the sequencers, so a branch stays among them only until its
// sequencer's next milestone: from then on it is reached through the milestones built on it.
func (f *Factory) candidateBranch(c *vertex.WrappedTx, slot uint32) *vertex.WrappedTx {
	if c.IsBranchTransaction() {
		if c.Slot() == slot {
			return c
		}
		return nil
	}
	id, ok := c.BaselineBranch()
	if !ok || id.Slot() != slot {
		return nil
	}
	return LookupVertex(f, id)
}

// PassedOver tells whether the branch policy passes over the branch in the target slot: the first
// move leaves it out, the slot's order puts it last (BranchPreferred), and later moves rank a
// candidate on it by value (ByBranchOrder).
func (f *Factory) PassedOver(br *vertex.WrappedTx) bool {
	f.passOverMutex.RLock()
	defer f.passOverMutex.RUnlock()
	_, found := f.passedOver[br.ID()]
	return found
}

// passOverPolicy returns the decision for the candidate branches: whether to pass over a branch,
// tracing the reason per branch and reporting chains that keep arriving late (lateLog). The
// late-arrival policy is evaluated once per slot over all its candidate branches, since a milestone's
// lateness counts only against the branches of its slot that hold it.
func (f *Factory) passOverPolicy(branches []*vertex.WrappedTx) func(br *vertex.WrappedTx) bool {
	bySlot := make(map[uint32][]*vertex.WrappedTx)
	for _, br := range branches {
		if br.Slot() >= attacher.SharedScoreActivationSlot {
			bySlot[br.Slot()] = append(bySlot[br.Slot()], br)
		}
	}
	late := make(map[*vertex.WrappedTx]string)
	for _, slotBranches := range bySlot {
		branchReasons, tooLate := lateBranches(slotBranches, f.Branches().Supply)
		for br, reason := range branchReasons {
			late[br] = reason
		}
		f.lateLog.record(tooLate)
	}
	f.lateLog.report(f.Log().Warnf, ledger.TickDuration())
	return func(br *vertex.WrappedTx) bool {
		if br.Slot() < attacher.SharedScoreActivationSlot {
			withheld, reason := withheldBranch(br)
			if withheld {
				f.Tracef(TraceTagFirstMove, "passing over branch %s: %s", br.IDShortString, reason)
			}
			return withheld
		}
		reason, found := late[br]
		if found {
			f.Tracef(TraceTagFirstMove, "[late milestone] passing over branch %s: %s", br.IDShortString, reason)
		}
		return found
	}
}

// The log of the late-arrival policy. A line per branch passed over is noise: a slow chain makes
// dozens a slot. Instead the policy keeps, per sequencer chain, its latest lateness in each slot where
// one of its milestones was too late, and reports a chain late in lateReportMin or more of the last
// lateReportSlots slots, once per lateReportSlots slots: a chain that keeps arriving late is either
// badly placed or withholding, and either way its operator is the one to act. The per-branch reasons
// are traced under TraceTagFirstMove.
const (
	lateReportSlots = 10
	lateReportMin   = 4
)

type (
	lateLog struct {
		chains map[base.ChainID]*lateChain
	}
	lateChain struct {
		name     string
		bySlot   map[uint32]lateSlot // slot of the late milestones -> the worst of them
		reported uint32              // slot of the last report, 0 if none
	}
	lateSlot struct {
		ticks    float64 // the largest lateness of the chain's too-late milestones of the slot
		branches int     // branches holding one of them, the largest count
	}
)

func newLateLog() *lateLog {
	return &lateLog{chains: make(map[base.ChainID]*lateChain)}
}

// record adds the too-late milestones of one slot's evaluation, with their lateness and the number of
// branches holding each. Repeated evaluations of the same slot overwrite with the worst value.
func (l *lateLog) record(tooLate map[*vertex.WrappedTx]lateMilestone) {
	for ms, lm := range tooLate {
		seqID := ms.SequencerID.Load()
		if seqID == nil {
			continue
		}
		c := l.chains[*seqID]
		if c == nil {
			c = &lateChain{name: ms.SequencerName(), bySlot: make(map[uint32]lateSlot)}
			l.chains[*seqID] = c
		}
		cur := c.bySlot[ms.Slot()]
		c.bySlot[ms.Slot()] = lateSlot{ticks: max(cur.ticks, lm.ticks), branches: max(cur.branches, lm.branches)}
	}
}

// report logs the chains late in lateReportMin or more of the last lateReportSlots slots, each at most
// once per lateReportSlots slots, and forgets slots that have left the window.
func (l *lateLog) report(logf func(string, ...any), tick time.Duration) {
	latest := uint32(0)
	for _, c := range l.chains {
		for slot := range c.bySlot {
			latest = max(latest, slot)
		}
	}
	for seqID, c := range l.chains {
		var ticks []float64
		branches := 0
		for slot, s := range c.bySlot {
			if slot+lateReportSlots <= latest {
				delete(c.bySlot, slot)
				continue
			}
			ticks = append(ticks, s.ticks)
			branches += s.branches
		}
		if len(c.bySlot) == 0 {
			delete(l.chains, seqID)
			continue
		}
		if len(ticks) < lateReportMin || (c.reported != 0 && c.reported+lateReportSlots > latest) {
			continue
		}
		c.reported = latest
		worst := slices.Max(ticks)
		logf("[late sequencer] %s (%s) arrived too late in %d of the last %d slots, by up to %.0f ticks (%.2f s), median %.0f; first moves passed over %d branches holding its milestones",
			seqID.StringShort(), c.name, len(ticks), lateReportSlots, worst, worst*tick.Seconds(), medianOf(ticks), branches)
	}
}

// ---- before the shared score: library upgrade 7's withholding check ----

// maxForkScan bounds how many milestones of one chain in one slot the fork clause reads.
const maxForkScan = 256

// withheldBranch tells whether the first move should pass over the branch because its chain
// predecessor was withheld (library upgrade 7, the sequencer's withholding policy): the chain
// entered the previous slot from an output two or more slots older than the branch; or, from
// the upgrade on, its final milestone reached this node only after the slot boundary; or the chain
// published, in the previous slot, a milestone committing to another bid than the final's. Each lets
// the branch bring in what the others had no chance to see: capital kept out of the slot, or a bid
// chosen after the branches. Where the DAG cannot tell, the branch is followed. Used for branches
// before the shared score only: from it each of these cases is private content, which adds nothing.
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

// ---- from the shared score: the late-arrival policy ----
//
// A milestone's lateness is the time it first reached this node minus its timestamp, in ticks. The
// own nodes of a network see the same milestone within about a tick of each other at any lateness,
// so lateness is mostly set by the sender (its clock, its build time, its place in the network, or a
// choice to hold back) rather than by the path to the receiver.
//
// A milestone of the previous slot is too late when its lateness exceeds
//
//	max(lateBound(capital, supply), median + lateMADFactor·MAD)
//
// where capital is the coverage its sequencer output presents (the chain's weight in the shared
// score), supply that of its baseline branch, and median and MAD the median lateness and median
// absolute deviation of all the previous slot's milestones held by the slot's branches. A branch
// holding a too-late milestone that fewer than half of the slot's branches hold is passed over.
//
//   - lateBound rises linearly from lateMinTicks for no capital to lateMaxTicks for a chain holding
//     1/lateFullCapitalShare of the supply or more. Passing over branches that hold a large chain's
//     milestone leaves that capital out of the next branch for whoever follows the policy, the deeper
//     split, so it takes a clearer case. Small chains are held to the tighter bound.
//   - The median + MAD guard lifts the bound for every milestone alike when the whole network is slow
//     or the node has just restarted and sees everything late. With lateMinSamples milestones or fewer
//     measured the policy does not act.
//   - A milestone held by half the branches or more passes: most of the slot has taken it in, so it
//     lifts nothing in a minority of branches.
//   - Content stamped after vertex.SharedContentLastTick counts in no branch's score; the policy
//     matters for milestones stamped by then and published late. With honest milestones built at the
//     sequencer pace up to the end of the slot, a withholder has to publish such content late enough
//     that they cannot take it in, which a bound of a few ticks catches.
const (
	lateMinTicks         = 4
	lateMaxTicks         = 10
	lateFullCapitalShare = 10
	lateMADFactor        = 6
	lateMinSamples       = 20
	lateMaxPerSlot       = 4096
)

// lateBound is the lateness in ticks above which a milestone whose chain brings the capital is too
// late, the supply being that of the milestone's baseline branch. An unknown supply gives the
// largest bound: where the capital cannot be judged, the milestone is not passed over lightly.
func lateBound(capital, supply uint64) float64 {
	full := supply / lateFullCapitalShare
	if full == 0 || capital >= full {
		return lateMaxTicks
	}
	return lateMinTicks + (lateMaxTicks-lateMinTicks)*float64(capital)/float64(full)
}

// lateMilestone is a too-late milestone's lateness in ticks and the number of branches holding it.
type lateMilestone struct {
	ticks    float64
	branches int
}

// lateBranches returns, for the branches of one slot, those holding a too-late milestone of the
// previous slot that fewer than half of them hold, with the reason, and the too-late milestones
// themselves. supplyOf gives a branch's supply.
func lateBranches(branches []*vertex.WrappedTx, supplyOf func(base.TransactionID) uint64) (map[*vertex.WrappedTx]string, map[*vertex.WrappedTx]lateMilestone) {
	if len(branches) < 2 {
		return nil, nil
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
		return nil, nil
	}
	sample := make([]float64, 0, len(lateness))
	for _, l := range lateness {
		sample = append(sample, l)
	}
	median := medianOf(sample)
	for i := range sample {
		sample[i] = max(sample[i]-median, median-sample[i])
	}
	slow := median + lateMADFactor*medianOf(sample)

	var ret map[*vertex.WrappedTx]string
	var tooLate map[*vertex.WrappedTx]lateMilestone
	for ms, l := range lateness {
		if 2*len(held[ms]) >= len(branches) {
			continue
		}
		capital, supply := milestoneCapital(ms, supplyOf)
		threshold := max(lateBound(capital, supply), slow)
		if l <= threshold {
			continue
		}
		if ret == nil {
			ret = make(map[*vertex.WrappedTx]string)
			tooLate = make(map[*vertex.WrappedTx]lateMilestone)
		}
		tooLate[ms] = lateMilestone{ticks: l, branches: len(held[ms])}
		for _, br := range held[ms] {
			ret[br] = fmt.Sprintf("milestone %s arrived %.0f ticks after its timestamp (threshold %.1f, capital %s of supply %s), held by %d of %d branches",
				ms.IDShortString(), l, threshold, util.Th(capital), util.Th(supply), len(held[ms]), len(branches))
		}
	}
	return ret, tooLate
}

// milestoneCapital is the coverage the milestone's sequencer output presents, the weight its chain
// has in the shared part of a branch's score, and the supply of the milestone's baseline branch.
// Either is 0 when unknown.
func milestoneCapital(ms *vertex.WrappedTx, supplyOf func(base.TransactionID) uint64) (capital, supply uint64) {
	if tx := ms.GetTransaction(); tx != nil {
		seqOut := tx.SequencerOutput()
		capital = ledger.Coverage(seqOut.Output, seqOut.ID, ms.Timestamp())
	}
	if bl, ok := ms.BaselineBranch(); ok {
		supply = supplyOf(bl)
	}
	return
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

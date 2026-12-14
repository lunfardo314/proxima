package task

import (
	"errors"
	"fmt"
	"github.com/lunfardo314/proxima/sequencer/mine"
	"math"
	"sort"
	"strings"
	"time"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/sequencer/delegationpool"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util"
)

const TraceTagProposal = "proposal"

// tagAlongBudgetFraction: tag-alongs may use up to this fraction of AttachmentCostBudget.
// Delegation freezes then use whatever remains of the full budget.
var tagAlongBudgetFraction = global.Fraction23

// newProposal takes initial incremental attacher only with endorsements
// and stem in it, and packages it with the transaction builder.
// It is ready to be filled up with tag-along inputs and delegations.
func (t *taskData) newProposal(a *attacher.IncrementalAttacher) (*proposal, error) {
	return t.newProposalWithTimestamp(a, t.targetTs)
}

func (t *taskData) newProposalWithTimestamp(a *attacher.IncrementalAttacher, ts base.LedgerTime) (*proposal, error) {
	t.Assertf(!a.IsClosed(), "!a.IsClosed()")

	seqPredVID := a.Extending()
	seqPred, ok := seqPredVID.OutputWithChainID()
	t.Assertf(ok, "newProposal: inconsistency: must be a chain output")

	var stem *ledger.OutputWithID
	if stemWrapped := a.Stem(); stemWrapped.VID != nil {
		stem = stemWrapped.OutputWithID()
		t.Assertf(!a.IsBranchTarget() || stem != nil, "newProposal: !a.IsBranchTarget() || stem != nil")
	}
	signatureType, privKey, pubKey := t.ControllerKeys()
	txb, err := txbuilder_seq.New(txbuilder_seq.Params{
		Timestamp:     ts,
		Predecessor:   &seqPred,
		Stem:          stem,
		SignatureType: signatureType,
		PrivateKey:    privKey,
		PublicKey:     pubKey,
		StateReader:   a.BaselineSugaredStateReader(),
		OracleConfig:  t.environment.OracleConfig(),
	})
	if err != nil {
		a.Close()
		return nil, fmt.Errorf("newProposal: %w", err)
	}
	// resolve effective name: on-chain name (from predecessor) takes priority, then config name
	if txb.EffectiveName() == "" {
		txb.SetName(t.environment.SequencerName())
	}
	for _, vid := range a.Endorsing() {
		if err = txb.AddEndorsement(vid.ID()); err != nil {
			a.Close()
			return nil, fmt.Errorf("newProposal: %w", err)
		}
	}

	txb.PutExplicitBaseline(a.ExplicitBaselineID())

	// Bound the attacher's past-cone descent by the build budget (task.ctx deadline), so tag-along
	// insertion cannot overrun the budget even under slow I/O.
	if dl, ok := t.ctx.Deadline(); ok {
		a.SetBuildDeadline(dl)
	}

	return &proposal{
		taskData:            t,
		IncrementalAttacher: a,
		SeqTxBuilder:        txb,
	}, nil
}

func (p *proposal) Close() {
	if p != nil {
		p.IncrementalAttacher.Close()
	}
}

type _inputCandidate struct {
	o     *ledger.OutputWithID
	wOut  vertex.WrappedOutput
	mine  *mine.Transit // set when the output is the tag-along of a mine transit
	topUp bool          // a top-up request
}

// tagAlongCandidateLess orders the tag-along backlog for consumption: biggest
// fee first, oldest first among equal fees. The whole balance of a tag-along
// output is the fee — the sequencer consumes it entirely.
//
// Top-up requests come last: their balance goes into the delegation, not to the
// sequencer, and a top-up freezing a delegation afresh on the sequencer's coverage
// must see that coverage after every askstop and withdrawal of the milestone.
//
// The equal-fee guard is what makes this an ordering at all. Comparing
// timestamps whenever the fee comparison merely fails to hold is not
// transitive, and sort.Slice fed a non-transitive comparator produces an
// arbitrary permutation in which the fee preference does not survive.
func tagAlongCandidateLess(a, b *_inputCandidate) bool {
	if a.topUp != b.topUp {
		return b.topUp
	}
	feeA, feeB := a.o.Output.TokenBalance(), b.o.Output.TokenBalance()
	if feeA != feeB {
		return feeA > feeB
	}
	return a.o.ID.Timestamp().Before(b.o.ID.Timestamp())
}

func (p *proposal) insertTagAlongInputs() {
	p.taskData.Tracef(TraceTagProposal, "insertTagAlongInputs")
	if p.Library.IsPreBranchConsolidationTimestamp(p.taskData.targetTs) {
		return
	}
	if p.InputsAreFull() {
		return
	}
	maxTagAlongs := p.taskData.MaxTagAlongInputs()
	if maxTagAlongs <= 0 {
		// max_tag_along_inputs == 0: the sequencer accepts no tag-along inputs
		return
	}
	tagAlongsInserted := 0

	outs := make([]*_inputCandidate, 0)

	p.Backlog().IterateOutputs(func(wOut vertex.WrappedOutput) bool {
		if !ledger.ValidSequencerPace(wOut.Timestamp(), p.taskData.targetTs) {
			return true
		}
		o := wOut.OutputWithID()
		outs = append(outs, &_inputCandidate{
			wOut:  wOut,
			o:     o,
			topUp: txbuilder_seq.IsTopUpRequest(*o),
		})
		return true
	})

	tip := p.Extending().VID
	outs = util.PurgeSlice(outs, func(el *_inputCandidate) bool {
		// do not put into iteration to avoid deadlock
		return !p.IsConsumedInThePastPath(el.o.ID, tip, p.BaselineSugaredStateReader)
	})
	// competing mine transits: only the canonical winner, only once its slot
	// settles, and only when no competitor addressed to another active sequencer
	// ranks above it
	registry := p.MineTransits()
	for _, o := range outs {
		mineTransitDescriptor(o, registry)
		// a transit not yet validated by an attacher is validated by the registry
		if o.mine != nil && o.mine.Pending {
			if m, ok := registry.Validated(o.mine.TxID); ok {
				o.mine = &m
			}
		}
	}
	var active func(seqID base.ChainID) bool // read off the tippool only when a transit is ranked
	outs = settleMineTransits(outs, p.taskData.targetTs, p.Library.PreBranchConsolidationTicks, func(c *_inputCandidate) []mine.Transit {
		if active == nil {
			active = p.activeSequencers()
		}
		return registry.Rivals(c.mine.Pred, c.mine.TxID, active)
	})
	sort.Slice(outs, func(i, j int) bool {
		return tagAlongCandidateLess(outs[i], outs[j])
	})

	// Self-throttle the tag-along phase to a fraction of the hard budget (scaled by sequencer pressure:
	// 2=full, 1=reduced, 0=none). The shared attacher enforces this reduced budget during descent — no
	// separate budget arithmetic here. Delegations later run against the full budget (see insertDelegations).
	budgetNumerator := p.TagAlongBudgetNumerator()
	tagAlongBudget := budgetNumerator * p.Library.AttachmentCostBudget / tagAlongBudgetFraction.Denominator
	p.SetEffectiveCostBudget(tagAlongBudget)

	for _, o := range outs {
		select {
		case <-p.ctx.Done():
			return
		default:
		}
		// Parse the command up front (pure, lock-free) so seqTxCost can be set before the descent.
		cmd, cmdValid, cmdErr := p.TxBuilderCommandFromOutput(*o.o)
		if cmdErr != nil {
			if !cmdValid {
				p.Backlog().AddToBlacklist(o.wOut)
				p.Backlog().ReportPermanentRejection(o.o.ID, cmdErr, func() string { return o.o.LinesSource("     ").String() })
				p.taskData.LogTx(time.Now(), fmt.Sprintf("tag-along[%s]: output %s PERMANENTLY rejected, reason = '%v'", p.Name, o.o.ID.StringShort(), cmdErr), o.o.ID.TransactionID())
			} else {
				p.taskData.WarnTopicf("tag_along", 1, "TAG_ALONG: output %s cannot be consumed as tag-along, reason = '%v'", o.o.ID.StringShort(), cmdErr)
				p.taskData.LogTx(time.Now(), fmt.Sprintf("tag-along[%s]: output %s temporarily skipped, reason = '%v'", p.Name, o.o.ID.StringShort(), cmdErr), o.o.ID.TransactionID())
			}
			continue
		}
		// a request on a delegation consumes the delegation too, as the baseline state has it:
		// an own milestone since the branch may have spent that output already, and spending it
		// again would make this milestone BAD. The request waits for a baseline that has it.
		if d, ok := cmd.(interface{ DelegationOutputID() base.OutputID }); ok {
			if dID := d.DelegationOutputID(); p.IsConsumedInThePastPath(dID, tip, p.BaselineSugaredStateReader) {
				p.taskData.WarnTopicf("tag_along", 1, "TAG_ALONG: output %s waits: its delegation %s is already spent by an own milestone",
					o.o.ID.StringShort(), dID.StringShort())
				continue
			}
		}
		// seqTxCost = builder cost after applying this command; the shared budget check (past cone + seqTxCost)
		// then runs during the input's descent, exceeding-early with ErrAttachmentBudgetExceeded if it doesn't fit.
		seqTxCost := p.SeqTxBuilder.AttachmentCost() + cmd.AttachmentCostDelta()
		valid, err := p.InsertInput(o.wOut, seqTxCost, func() (bool, error) {
			return cmd.Apply(p.SeqTxBuilder)
		})
		if !valid {
			p.Backlog().AddToBlacklist(o.wOut)
			p.Backlog().ReportPermanentRejection(o.o.ID, err, func() string { return o.o.LinesSource("     ").String() })
			p.taskData.LogTx(time.Now(), fmt.Sprintf("tag-along[%s]: output %s PERMANENTLY rejected, reason = '%v'", p.Name, o.o.ID.StringShort(), err), o.o.ID.TransactionID())
		} else {
			if err != nil {
				if strings.Contains(err.Error(), "already consumed") {
					p.Backlog().RemoveOutput(o.wOut)
				}
				// A dependency not yet attached on this node, such as the first transaction of a pair a
				// wallet submits together: this attempt has solicited it and a later loop takes the
				// output. Expected while the output is young; a warning once it is a slot old.
				if errors.Is(err, attacher.ErrIncrementalInputNotSolid) &&
					p.taskData.targetTs.TicksSinceGenesis()-o.o.ID.Timestamp().TicksSinceGenesis() < base.TicksPerSlot {
					p.taskData.LogTopicf("tag_along", 2, "TAG_ALONG: output %s waits for its past cone to be solid: '%v'", o.o.ID.StringShort(), err)
				} else {
					p.taskData.WarnTopicf("tag_along", 1, "TAG_ALONG: output %s cannot be consumed as tag-along, reason = '%v'", o.o.ID.StringShort(), err)
				}
				p.taskData.LogTx(time.Now(), fmt.Sprintf("tag-along[%s]: output %s temporarily skipped, reason = '%v'", p.Name, o.o.ID.StringShort(), err), o.o.ID.TransactionID())
			} else {
				p.taskData.Assertf(cmd != nil, "cmd != nil")
				p.taskData.LogTopicf("tag_along", 1, "TAG_ALONG: output %s has been added to '%s', cmd='%s'",
					o.o.ID.StringShort(), p.Name, cmd.Lines().Join(", "))
				p.taskData.LogTx(time.Now(), fmt.Sprintf("tag-along[%s]: output %s consumed, cmd='%s'", p.Name, o.o.ID.StringShort(), cmd.Lines().Join(", ")), o.o.ID.TransactionID())
				tagAlongsInserted++
			}
		}
		if p.InputsAreFull() || tagAlongsInserted >= maxTagAlongs {
			return
		}
	}
}

func (p *proposal) insertDelegations() {
	p.taskData.Tracef(TraceTagProposal, "insertDelegations IN")
	defer p.taskData.Tracef(TraceTagProposal, "insertDelegations OUT")

	if p.Library.IsPreBranchConsolidationTimestamp(p.taskData.targetTs) {
		return
	}
	if p.InputsAreFull() {
		return
	}
	// max_frozen 0: the sequencer is winding down and freezes nothing, not even in bootstrap mode
	if p.FreezesNothing() {
		return
	}
	// under the ledger's minimum sequencer balance a fresh freeze is refused
	if p.BelowMinSequencerBalance() {
		return
	}

	// Delegations run against the full hard budget (they use whatever the tag-along phase left).
	p.SetEffectiveCostBudget(p.Library.AttachmentCostBudget)

	// candidates with assigned optimal freeze epochs, from the in-memory pool (sorted, largest first)
	toFreeze := p.selectDelegationsToFreeze()
	// from library upgrade 7 the ledger judges every fresh freeze against the coverage after the whole
	// milestone: a sequencer qualifying by coverage alone admits the planned freezes as a batch, unless
	// a batch of this slot already fell short
	if !p.taskData.slotData.CoverageBatchFailed() {
		var batch uint64
		for _, d := range toFreeze {
			batch += d.amount
		}
		p.SetCoverageBatch(batch)
	}
	for _, d := range toFreeze {
		select {
		case <-p.ctx.Done():
			return
		default:
		}
		if p.Backlog().IsInBlacklist(d.outputID) {
			continue
		}
		// MANDATORY objective read: the pool cannot know whether the master reclaimed
		// during the safe-revocation window. Fetch the current output; if gone or no
		// longer a delegation targeting us, skip (caught lazily here, no scan needed).
		// The skip is expected to be transient — the master transitioned the output
		// and the next pool discovery re-reads it from the committed state. It is
		// logged because a skip that persists means the pool entry has gone stale and
		// the delegation will silently stop being frozen.
		owid, err := p.StateReader().GetOutputWithID(d.outputID)
		if err != nil || owid == nil {
			p.taskData.WarnTopicf("tag_along", 1, "FREEZE skipped, id = %s: output %s is not in the state",
				d.chainID.String(), d.outputID.StringShort())
			continue
		}
		dOut, ok := ledger.AsDelegationOutput(owid.Output, owid.ID)
		if !ok || dOut.Target != p.SequencerID() {
			p.taskData.WarnTopicf("tag_along", 1, "FREEZE skipped, id = %s: output %s no longer delegates to this sequencer",
				d.chainID.String(), d.outputID.StringShort())
			continue
		}
		wOut := attacher.AttachOutputWithID(*owid, p.taskData)
		freezeUntilEpoch := d.freezeUntilEpoch
		// FreezeDelegation adds +1 input and +1 output → +2 cost units. seqTxCost is the builder cost after
		// applying it; the shared budget check (past cone + seqTxCost) runs during the input's descent.
		seqTxCost := p.SeqTxBuilder.AttachmentCost() + 2
		valid, err := p.InsertInput(wOut, seqTxCost, func() (bool, error) {
			succIdx, valid1, err1 := p.FreezeDelegation(&dOut, freezeUntilEpoch)
			if err1 == nil {
				// a freeze shortened to what the sequencer can pay ends earlier than placed
				state, err2 := ledger.DelegateLockStateFromBytesWithLib(p.ProducedOutputs[succIdx].MustAt(ledger.DelegationNumElements-1), p.Library)
				util.AssertNoError(err2)
				if state.LastFrozenEpoch != freezeUntilEpoch {
					p.placement.move(freezeUntilEpoch, state.LastFrozenEpoch, d.amount)
				}
			}
			return valid1, err1
		})
		if err != nil {
			if valid {
				if strings.Contains(err.Error(), "already consumed") {
					p.Backlog().RemoveOutput(wOut)
				}
				p.taskData.WarnTopicf("tag_along", 1, "FREEZE failed, id = %s, oid = %s, reason = '%v'",
					d.chainID.String(), d.outputID.StringShort(), err)
			} else {
				p.Backlog().AddToBlacklist(wOut)
				p.taskData.WarnTopicf("tag_along", 0, "FREEZE failed PERMANENTLY, id = %s, oid = %s, reason = '%v'",
					d.chainID.String(), d.outputID.StringShort(), err)
			}
		} else {
			p.taskData.LogTopicf("freeze_delegation", 1, "FREEZE delegation %s, oid = %s",
				d.chainID.String(), d.outputID.StringShort())
		}

		if p.InputsAreFull() {
			return
		}
	}
}

func (p *proposal) insertInputs() {
	p.placement = p.newFreezePlacement()
	p.SeqTxBuilder.SetFreezeEpochPicker(p.placement.place)
	if p.IsBootstrapMode() {
		// Bootstrapping the network: the whole budget goes to freezing delegations, tag-along waits.
		// Delegations unfreeze while the network is down, and their amounts stop contributing to the
		// coverage delta, which can leave the coverage below the health threshold and make branches
		// impossible. Re-freezing is what brings that coverage back, and the milestone which does it
		// must be able to spend everything it has on it.
		p.insertDelegations()
		return
	}
	// tag-alongs first: they use up to tagAlongBudgetFraction of the attachment cost budget.
	// delegations second: they use whatever remains of the full budget.
	p.insertTagAlongInputs()
	p.insertDelegations()
}

// freezePlacement is where this proposal's freezes go: the amount-weighted
// load D and the frozen count C over the reachable epochs, read once from the
// delegation pool and credited as freezes are placed, so the freeze pass and a
// top-up request that freezes a delegation spread the load the same way. nil
// when the sequencer freezes nothing.
type freezePlacement struct {
	txEpoch    uint32
	reach      uint32
	D, C       []uint64
	cap        uint64
	candidates []delegationpool.Candidate
}

// newFreezePlacement reads the pool once for this proposal.
// See kb/archive/shipped/delegation_freeze_distribution.md.
func (p *proposal) newFreezePlacement() *freezePlacement {
	// the cap is the sequencer's own max_frozen_delegations; 0 = it freezes no delegations
	maxFrozenPerEpoch := uint64(p.SeqTxBuilder.MaxFrozenDelegationsPerEpoch())
	if maxFrozenPerEpoch == 0 {
		return nil
	}
	if p.IsBootstrapMode() {
		// the cap bounds per-milestone work in the steady state; while bootstrapping, refusing a
		// freeze because an epoch is full leaves exactly the coverage we are trying to restore
		// unfrozen. The attachment cost budget remains the real bound.
		maxFrozenPerEpoch = math.MaxUint64
	}
	chainEpochSlots, chainMaxFrozenEpochs := p.SeqTxBuilder.ChainDelegationParams()
	slot := p.TxData.Timestamp.Slot
	txEpoch := p.EpochFromSlotDirect(p.SequencerID(), slot, chainEpochSlots)
	N := uint32(chainMaxFrozenEpochs)

	candidates, load, count := p.DelegationPoolSnapshot(slot, p.SeqTxBuilder.MaxDelegatorCut())
	ret := &freezePlacement{txEpoch: txEpoch, reach: N, D: make([]uint64, N), C: make([]uint64, N), cap: maxFrozenPerEpoch, candidates: candidates}
	for e, amt := range load {
		if e >= txEpoch && e < txEpoch+N {
			ret.D[e-txEpoch] += amt
		}
	}
	for e, cnt := range count {
		if e >= txEpoch && e < txEpoch+N {
			ret.C[e-txEpoch] += cnt
		}
	}
	return ret
}

// place returns the last epoch a freeze of amount runs to: the latest epoch under
// the per-epoch cap whose load is within amount/2 of the least, credited so later
// placements in this proposal still spread. D carries other sequencers' unfreezes
// too, so hardly any epoch is empty: the slack keeps small differences from cutting
// a freeze short, since a shorter freeze unfreezes more often, while a delegation
// still avoids landing on one of comparable size. ok is false when every reachable
// epoch is at the cap.
func (fp *freezePlacement) place(amount uint64) (untilEpoch uint32, ok bool) {
	if fp == nil {
		return 0, false
	}
	i, ok := latestArgminUnderCap(fp.D, fp.C, fp.reach, fp.cap, amount/2)
	if !ok {
		return 0, false
	}
	fp.D[i] += amount
	fp.C[i]++
	return fp.txEpoch + i, true
}

// unplace takes back the weight of a freeze ending at untilEpoch that this
// proposal's lineage does not hold.
func (fp *freezePlacement) unplace(untilEpoch uint32, amount uint64) {
	if untilEpoch < fp.txEpoch || untilEpoch >= fp.txEpoch+fp.reach {
		return
	}
	i := untilEpoch - fp.txEpoch
	fp.D[i] -= min(fp.D[i], amount)
	fp.C[i] -= min(fp.C[i], 1)
}

// move credits a placed freeze to the epoch it actually ends at.
func (fp *freezePlacement) move(from, to uint32, amount uint64) {
	fp.unplace(from, amount)
	if to < fp.txEpoch || to >= fp.txEpoch+fp.reach {
		return
	}
	fp.D[to-fp.txEpoch] += amount
	fp.C[to-fp.txEpoch]++
}

func (p *proposal) makeTx() (*transaction.Transaction, string, error) {
	p.Close()

	txBytes, loader, err := p.BytesWithInputLoader()
	if err != nil {
		return nil, "", err
	}
	if size := p.OracleDeclarationSkipped(); size > 0 {
		p.Log().Warnf("[oracle] milestone carries no oracle declaration: with it the sequencer output would be %d bytes, over the limit of %d. Remove oracle entries from the sequencer data",
			size, transaction.MaxOutputSize)
	}
	tx, err := transaction.ParseAndValidate(txBytes, loader)
	if err != nil {
		if tx != nil {
			return tx, tx.String(), err
		}
		return nil, "", err
	}
	return tx, tx.String(), nil
}

type _delegationToFreeze struct {
	chainID          base.ChainID
	outputID         base.OutputID
	amount           uint64
	freezeUntilEpoch uint32
}

// selectDelegationsToFreeze takes the freezable candidates of the proposal's
// placement (read once from the in-memory delegation pool, no per-proposal
// trie scan) and assigns each an optimal freeze epoch so the unfrozen amount
// spreads as evenly as possible across the reachable epochs. This minimizes
// coverage fluctuation and scales to thousands of delegations.
// See kb/archive/shipped/delegation_freeze_distribution.md.
func (p *proposal) selectDelegationsToFreeze() []_delegationToFreeze {
	if p.placement == nil || len(p.placement.candidates) == 0 {
		return nil
	}
	candidates := p.placement.candidates
	// freeze the largest delegations first (biggest coverage impact); ts tiebreak
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].Amount != candidates[j].Amount {
			return candidates[i].Amount > candidates[j].Amount
		}
		return candidates[i].OutputID.Timestamp().Before(candidates[j].OutputID.Timestamp())
	})
	tip := p.Extending().VID
	ret := make([]_delegationToFreeze, 0, len(candidates))
	for _, c := range candidates {
		// a top-up request may already have consumed the candidate in this
		// proposal and placed its freeze
		if p.SeqTxBuilder.IsConsumed(c.OutputID) {
			continue
		}
		// already frozen in this milestone chain -> skip, before placement, so it
		// takes no load. A pending freeze not on this tip's past cone was carried by
		// a milestone this lineage does not hold: it is frozen again, and its old
		// weight leaves this proposal's load vector.
		// warning: IsConsumedInThePastPath must not be called inside InsertInput's
		// closure (lock-ordering deadlock), hence the check here.
		if p.IsConsumedInThePastPath(c.OutputID, tip, p.BaselineSugaredStateReader) {
			continue
		}
		if c.Pending != nil {
			p.placement.unplace(c.Pending.UntilEpoch, c.Pending.Amount)
		}
		// Longest freeze that does not concentrate: the latest epoch under the per-epoch
		// cap whose load, own and network-wide, is close to the least (see place). Applied to every freeze — first-time
		// AND continuation. A continuation must rebalance, not re-freeze to the fixed
		// maximum: anchoring the re-freeze to txEpoch discards the phase set at first
		// freeze, so delegations that unfreeze together (e.g. all of them after a network
		// outage) collapse onto one epoch and, being D-blind, never separate again.
		// Rebalancing on every freeze keeps D even and self-heals such concentration,
		// while the placement still hands each delegation the longest freeze the load allows.
		until, ok := p.placement.place(c.Amount)
		if !ok {
			// every reachable epoch is at the per-epoch frozen cap: refuse this freeze for
			// now (the delegation stays unfrozen and is retried in a later milestone).
			continue
		}
		ret = append(ret, _delegationToFreeze{
			chainID:          c.ChainID,
			outputID:         c.OutputID,
			amount:           c.Amount,
			freezeUntilEpoch: until,
		})
	}
	return ret
}

// latestArgminUnderCap returns the largest index in [0,reach) whose load is at most
// slack above the minimum load among epochs whose frozen count is still below cap.
// ok is false when every reachable epoch is already at the cap. Later index wins
// (a longer freeze is preferred).
func latestArgminUnderCap(D, C []uint64, reach uint32, capPerEpoch, slack uint64) (uint32, bool) {
	found := false
	var minLoad uint64
	for i := uint32(0); i < reach; i++ {
		if C[i] < capPerEpoch && (!found || D[i] < minLoad) {
			minLoad = D[i]
			found = true
		}
	}
	if !found {
		return 0, false
	}
	for i := reach; i > 0; i-- {
		if C[i-1] < capPerEpoch && D[i-1] <= minLoad+slack {
			return i - 1, true
		}
	}
	panic("latestArgminUnderCap: unreachable")
}

// latestArgmin returns the largest index in [0,reach) holding the minimum value.
// Later index wins ties: a longer freeze is economically preferred.
func latestArgmin(D []uint64, reach uint32) uint32 {
	best := uint32(0)
	minLoad := D[0]
	for i := uint32(1); i < reach; i++ {
		if D[i] <= minLoad {
			minLoad = D[i]
			best = i
		}
	}
	return best
}

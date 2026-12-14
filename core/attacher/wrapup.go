package attacher

import (
	"bytes"

	"fmt"
	"time"

	"github.com/lunfardo314/proxima/core/core_modules/branches"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/freezeburn"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/lunfardo314/proxima/util"
)

func (a *milestoneAttacher) wrapUpAttacher() error {
	a.finals.baseline = *a.pastCone.GetBaseline()
	a.finals.numVertices = a.pastCone.NumVertices()

	delta := a.CoverageDelta()
	slotInflation := a.SlotInflation()
	a.finals.CoverageDelta = delta
	a.finals.LedgerCoverage = a.FinalLedgerCoverage(a.vid.Timestamp(), delta)
	a.finals.SlotInflation = slotInflation
	a.finals.Supply = a.BaselineSupply() + slotInflation - freezeburn.BurnedAt(a.finals.baseline.Slot(), a.vid.Slot())

	// Cross-check the coverageDelta declared on this milestone's produced
	// sequencer constraint against what the attacher computed from its past
	// cone. Runs for EVERY milestone (branch and non-branch). On mismatch the
	// milestone is rejected (the value comes from the wire / a remote producer).
	if err := a.enforceSeqCoverageDelta(delta); err != nil {
		return err
	}

	// The adjusted coverage, the sequencers' decision score (kb/coverage_adjustment.md). Never validated. Left unset against a
	// floor-substitute baseline, which is not the history the producer built on.
	if !a.vid.BaselineSubstituted() {
		if score, adjustedDelta, ok := a.FinalScore(a.vid.Timestamp()); ok {
			a.vid.SetScore(score)
			a.finals.AdjustedCoverageDelta = &adjustedDelta
		}
	}

	if a.vid.IsBranchTransaction() {
		return a.commitBranch()
	}
	return nil
}

// enforceSeqCoverageDelta cross-checks the coverageDelta declared on this
// milestone's produced sequencer output (sequencer constraint, arg 2) against
// the attacher-computed value. We do NOT panic on mismatch: the declared value
// comes from the wire and a malformed remote milestone must not crash the node.
// The vertex is rejected instead (caller marks it Bad). Gated by
// constEnforceCoverageDeltaMonotonicity (off in certain hand-built attacher
// tests that cannot declare the attacher-computed coverage).
//
// coverageDelta is only meaningful relative to the milestone's OWN canonical
// baseline. During snapshot restore + forward-sync, a milestone gets re-attached
// against the snapshot anchor branch, whose slot is >= the milestone's own slot
// (baseline slot > milestone slot for pre-anchor milestones, or == for milestones
// in the anchor's own slot whose canonical baseline is an earlier branch). In
// real-time a milestone matching its canonical baseline yields declared==computed
// and never reaches here; a non-match with baseline slot >= milestone slot is the
// foreign-baseline sync re-attach, so the recomputed value is meaningless and we
// skip the cross-check instead of rejecting — otherwise the sync path wedges
// permanently (the rejected milestone cascades BAD to every branch pulled behind
// it). The skip is silent unless the "sync" log topic is verbose. The
// strict-increase invariant is still enforced on-chain by _enforceCoverageAdvance
// (declared-vs-declared, baseline-agnostic).
// recomputedAgainstForeignBaseline tells whether this milestone was attached against a baseline
// other than the one its producer built on, so that values recomputed from its past cone cannot be
// compared with the producer's:
//   - a baseline of a later slot than the milestone: the forward-sync anchor after a snapshot
//     restore, against which older milestones are re-attached;
//   - a baseline substituted by the retained-history floor, whose state and branch inflation differ
//     from those the producer used;
//   - before library upgrade 4 (kb/library_upgrade4.md), also a baseline of the milestone's own slot. That is the baseline of
//     every live non-branch milestone, which was therefore never checked; from upgrade 4 such a
//     baseline is the producer's own, unless substituted, and the milestone is checked.
func (a *milestoneAttacher) recomputedAgainstForeignBaseline(baseline base.TransactionID) bool {
	switch {
	case baseline.Slot() > a.vid.Slot():
		return true
	case a.vid.BaselineSubstituted():
		return true
	case baseline.Slot() == a.vid.Slot():
		return !ledger.L(a.vid.Slot()).HasUpgrade4()
	}
	return false
}

func (a *milestoneAttacher) enforceSeqCoverageDelta(delta uint64) error {
	if !ledger.L(a.vid.Slot()).EnforceCoverageDeltaMonotonicity {
		return nil
	}
	var declared uint64
	var ok, detached bool
	a.vid.RUnwrap(vertex.UnwrapOptions{
		DetachedVertex: func(_ *vertex.DetachedVertex) {
			detached = true
		},
		Vertex: func(v *vertex.Vertex) {
			seqData := v.SequencerTransactionData()
			if seqData == nil {
				return
			}
			seqO := v.MustProducedOutputAt(seqData.SequencerOutputIndex)
			if sc, idx := seqO.SequencerConstraint(); idx != 0xff {
				declared = sc.CoverageDelta
				ok = true
			}
		},
	})
	if detached {
		// force-detached by the memDAG size backstop during wrap-up: no verdict, like the other force-detach sites
		return fmt.Errorf("%w: own vertex %s force-detached during wrap-up", errDetachedInAttacher, a.vid.IDShortString())
	}
	if !ok {
		return fmt.Errorf("milestone %s rejected: cannot read coverageDelta from sequencer constraint", a.vid.IDShortString())
	}
	if declared == delta {
		return nil
	}
	// Recomputed against a baseline other than the producer's, the value is meaningless: do not
	// reject, skip the cross-check. An expected, benign consequence of snapshot-restore and
	// forward-sync, so silent unless the "sync" log topic is verbose (logger.topics.sync >= 1).
	if a.recomputedAgainstForeignBaseline(a.finals.baseline) {
		a.WarnTopicf("sync", 1, "coverageDelta cross-check skipped for milestone %s attached against baseline %s (substituted: %v): computed=%s seqConstraint=%s",
			a.vid.IDShortString(), a.finals.baseline.StringShort(), a.vid.BaselineSubstituted(), util.Th(delta), util.Th(declared))
		return nil
	}
	// coverageDelta is not among the hard-halt invariants (only trie root and total supply
	// are): a mismatch here warns and rejects the milestone but never shuts the node down —
	// it can be perturbed by the transient detach/reattach race, so it must not be fatal.
	a.Log().Warnf("coverageDelta mismatch in milestone %s: computed=%s declared=%s",
		a.vid.IDShortString(), util.Th(delta), util.Th(declared))
	return fmt.Errorf("milestone %s rejected: coverageDelta mismatch computed=%s declared=%s",
		a.vid.IDShortString(), util.Th(delta), util.Th(declared))
}

// commitBranch prepares a deferred branch commit. The actual DB write is deferred
// until the branch state is requested via Branches.GetStateReaderForTheBranch().
// Returns an error if the produced stem's declared aggregates disagree with
// what the attacher computed from its past cone (metadata-refactor §6 D1,
// §9.6 — the branch is invalidated rather than crashing the node).
func (a *milestoneAttacher) commitBranch() error {
	a.Assertf(a.vid.IsBranchTransaction(), "a.vid.IsBranchTransaction()")

	// compute mutations from past cone (same as before)
	muts, stats, committedTxs := a.pastCone.Mutations()

	// Enforce the branch-delta token-conservation invariant HERE, at construction, before the
	// pending commit is stored — created == deleted + slotInflation, the exact invariant
	// updateTrie checks at the deferred commit (a.finals.SlotInflation feeds
	// RootRecParams.SlotInflation; upgrade UTXOs injected at commit carry 0 tokens, so the two
	// sums stay identical). Per-transaction in/out conservation is already enforced at Stage-3
	// validation, so an aggregate mismatch over the whole branch delta is not a recoverable
	// condition — it is a gross attacher consistency bug (e.g. the past cone was internally
	// inconsistent when muts and the inflation aggregate were derived). Continuing is pointless:
	// shut the node down loudly but gracefully so the last good committed state is preserved
	// (nothing is written) and the divergence is captured at its source instead of detonating
	// far away later in the deferred updateTrie commit.
	if stats.AmountCreated != stats.AmountDeleted+a.finals.SlotInflation {
		err := fmt.Errorf("branch %s: mutation set not conserved: created(%s) != deleted(%s) + slotInflation(%s), diff %s",
			a.vid.IDShortString(), util.Th(stats.AmountCreated), util.Th(stats.AmountDeleted), util.Th(a.finals.SlotInflation),
			util.Th(int(stats.AmountCreated)-int(stats.AmountDeleted+a.finals.SlotInflation)))
		a.Log().Errorf("%v\n-------- mutations --------\n%s", err, muts.Lines("    ").String())
		a.GracefulShutdown(err.Error())
		return err
	}

	// Library upgrade 8: the crossing branch deletes the burned outputs from its baseline
	// (kb/burn_frozen.md). A baseline lacking any of them comes from a lineage that spent a
	// frozen output, and cannot cross. The deletions go into the pending mutations, so every
	// reader of the branch sees them; the commit's invariant counts them as burned.
	var burned uint64
	if freezeburn.IsCrossing(a.finals.baseline.Slot(), a.vid.Slot()) {
		rdr := a.baselineStateReader()
		if oid, missing := freezeburn.MissingFromBaseline(rdr.HasUTXO); missing {
			return fmt.Errorf("branch %s crosses library upgrade 8 on baseline %s, which lacks burned output %s",
				a.vid.IDShortString(), a.finals.baseline.StringShort(), oid.StringShort())
		}
		var errBurn error
		if burned, errBurn = freezeburn.DeleteBurned(muts, rdr.GetUTXO); errBurn != nil {
			return errBurn
		}
		if burned != freezeburn.BurnedAmount() {
			return fmt.Errorf("branch %s: burned %s motes, the list holds %s", a.vid.IDShortString(), util.Th(burned), util.Th(freezeburn.BurnedAmount()))
		}
		a.Log().Infof("[freezeburn] branch %s burns %d outputs, %s motes, on baseline %s",
			a.vid.IDShortString(), len(freezeburn.BurnedOutputIDs()), util.Th(burned), a.finals.baseline.StringShort())
	}

	seqID, stemOID := a.vid.MustSequencerIDAndStemID()

	// extract stem and sequencer outputs from the branch transaction (before detach)
	stemOutput, seqOutput, err := a.extractBranchOutputs(stemOID, seqID)
	if err != nil {
		return err
	}

	// derive previous branch ID from the stem link, and read the on-chain
	// aggregates the produced stem carries (post metadata-refactor).
	stemLock, ok := stemOutput.Output.StemLock()
	util.Assertf(ok, "commitBranch: stem lock not found")
	// an unreadable DAG delta element is refused like any other stem-value mismatch
	dagDeltaData, ok := stemOutput.Output.DAGDeltaData()
	if !ok {
		return fmt.Errorf("branch %s: %w: stem DAG delta data not readable", a.vid.IDShortString(), errStemValueMismatch)
	}
	previousBranchID := stemLock.PredecessorOutputID.TransactionID()

	// Cross-check the stem's declared deterministic values against what this
	// attacher computed from its past cone (metadata-refactor §6 D1). Mismatch
	// invalidates the branch — return the error so the runner marks it Bad.
	if err := a.enforceStemValues(stemLock, dagDeltaData, muts); err != nil {
		return err
	}

	// Branch health is enforced HERE, in Go, not on the immutable ledger (a health
	// gate baked into the stem constraint can deadlock a restart from an old
	// snapshot once frozen coverage expires). An unhealthy branch is rejected unless
	// it belongs to the bootstrap chain (always exempt, as elsewhere). The threshold
	// is the one which applies in the branch's own slot, so a configured relief window
	// relaxes acceptance and LRB selection by the same rule. The `healthy` bool is
	// reused below for the branch-slot evidence so metrics and enforcement always agree.
	//
	// Enforcement applies ONLY to real-time attachment, never to sync re-attachment.
	// During snapshot-restore + forward-sync a branch is re-attached against a
	// foreign baseline (the snapshot anchor) whose slot is >= the branch's own; the
	// attacher-computed coverageDelta is then meaningless (enforceSeqCoverageDelta
	// skips its cross-check for exactly this reason), and the branch is historical,
	// already governed by LRB selection (which respects health at the consensus
	// level). Re-rejecting it here would wedge sync.
	healthy := global.IsHealthyBranchAt(a.vid.Slot(), a.finals.CoverageDelta, a.finals.Supply)
	realTimeAttachment := a.finals.baseline.Slot() < a.vid.Slot()
	if realTimeAttachment && !healthy && seqID != base.BoostrapSequencerID {
		return fmt.Errorf("branch %s rejected: unhealthy coverage delta %s of total supply %s",
			a.vid.IDShortString(), util.Th(a.finals.CoverageDelta), util.Th(a.finals.Supply))
	}

	// build root record params for deferred commit. SlotInflation here is the
	// updateTrie input/output amount invariant only (consumed + slotInflation
	// == produced). It must match the actual mutations the attacher saw — i.e.
	// the milestone attacher's past-cone slot inflation, which can differ from
	// the sequencer-declared stem.SlotInflation if the attacher's past cone
	// has extra vertices (consensus mismatch between Go and stem is a separate
	// concern surfaced in Phase D).
	params := &multistate.RootRecordParams{
		StemOutputID:  stemOID,
		SeqID:         seqID,
		SlotInflation: a.finals.SlotInflation,
		Burned:        burned,
	}

	// submit to Branches as a pending (deferred) commit. Aggregates are passed
	// directly so the cached BranchData can answer queries before commit.
	a.Branches().AddPendingBranch(a.vid.ID(), &branches.PendingBranchCommit{
		Mutations:          muts,
		RootRecParams:      params,
		BaselineBranchID:   a.finals.baseline,
		PreviousBranchID:   previousBranchID,
		TxIDTTLSlots:       a.TxIDStateTTLSlots,
		BranchTxIDTTLSlots: a.BranchTxIDStateTTLSlots,
		CommittedTxs:       committedTxs,
		SequencerName:      a.vid.SequencerName(),
		Supply:             stemLock.TotalSupply,
		TotalCoverage:      stemLock.TotalCoverage,
		// coverageDelta lives on the sequencer constraint now; a.finals.CoverageDelta
		// is the attacher-computed value, already cross-checked against it.
		CoverageDelta:            a.finals.CoverageDelta,
		AdjustedCoverageDelta:    a.finals.AdjustedCoverageDelta,
		FrozenCoverage:           dagDeltaData.FrozenCoverage,
		SlotInflation:            stemLock.SlotInflation,
		NumConfirmedTransactions: dagDeltaData.NumConfirmedTransactions,
		NumSeqTransactions:       dagDeltaData.NumSeqTransactions,
		NumSeq:                   dagDeltaData.NumSeq,
		BaselineRoot:             dagDeltaData.BaselineRoot,
		InflationBonus:           a.vid.InflationAmount(),
	}, stemOutput, seqOutput)

	// register the branch's newly-committed (not-rooted) vertex set for fine-grained pruning
	// (before PastCone is discarded). NOT the full VertexSet: registering the inherited rooted
	// boundary too re-pinned old vertices under every successor branch and leaked the memDAG
	// (see PastConeBase.CommittedVertexSet).
	a.RegisterBranchVertices(a.vid.ID(), previousBranchID, a.pastCone.PastConeBase.CommittedVertexSet())

	// evidence branch slot eagerly (not deferred) — needed for network progress tracking
	a.EvidenceBranchSlot(a.vid.Slot(), healthy)

	// stats still set locally for logging
	a.finals.MutationStats = stats
	// a.finals.StateRoot is NOT set — it will be computed at deferred commit time

	branchID := a.vid.ID()
	// the oracle data is kept only when the stem commits to exactly it, so every copy can be checked
	data := a.deltaValues.Oracle.Bytes()
	if data != nil && dagDeltaData.HasOracleCommitment && bytes.Equal(oracle.Commitment(data), dagDeltaData.OracleCommitment) {
		a.StoreOracleData(branchID, data)
	}
	a.LogTx(time.Now(), fmt.Sprintf("included in pending branch %s", branchID.StringShort()), committedTxs...)
	return nil
}

// extractBranchOutputs extracts stem and sequencer outputs from the branch transaction vertex.
// Must be called before the vertex is detached (ConvertToDetached).
// extractBranchOutputs returns errDetachedInAttacher when the memDAG size backstop has detached the branch's vertex
// during wrap-up: no verdict on the branch.
func (a *milestoneAttacher) extractBranchOutputs(stemOID base.OutputID, seqID base.ChainID) (stem, seqOut *ledger.OutputWithID, err error) {
	detached := false
	a.vid.RUnwrap(vertex.UnwrapOptions{
		DetachedVertex: func(_ *vertex.DetachedVertex) {
			detached = true
		},
		Vertex: func(v *vertex.Vertex) {
			seqData := v.SequencerTransactionData()
			util.Assertf(seqData != nil, "extractBranchOutputs: sequencer data is nil")

			// stem output
			stemO := v.MustProducedOutputAt(stemOID.Index())
			stem = &ledger.OutputWithID{Output: stemO.Clone(), ID: stemOID}

			// sequencer output
			seqIdx := seqData.SequencerOutputIndex
			seqO := v.MustProducedOutputAt(seqIdx)
			seqOID := a.vid.OutputID(seqIdx)
			seqOut = &ledger.OutputWithID{Output: seqO.Clone(), ID: seqOID}
		},
	})
	if detached {
		return nil, nil, fmt.Errorf("%w: own vertex %s force-detached during wrap-up", errDetachedInAttacher, a.vid.IDShortString())
	}
	util.Assertf(stem != nil && seqOut != nil, "extractBranchOutputs: failed to extract outputs from %s", a.vid.IDShortString)
	return
}

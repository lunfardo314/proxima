package attacher

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/freezeburn"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/lines"
)

func (a *milestoneAttacher) checkConsistencyBeforeWrapUp() (err error) {
	if a.vid.GetTxStatus() == vertex.Bad {
		return fmt.Errorf("checkConsistencyBeforeWrapUp: vertex %s is BAD", a.vid.IDShortString())
	}
	if a.vid.IsBranchTransaction() {
		// the oracle data needs the body of every sequencer transaction of the delta
		vals, ok := a.pastCone.DAGDeltaValues()
		if !ok {
			return fmt.Errorf("%w: a sequencer transaction in the delta of branch %s has no body", ErrAttacherTransientStaleState, a.vid.IDShortString())
		}
		a.deltaValues = &vals
	}
	if a.Branches().EarliestSlot() >= a.vid.Slot() {
		// attacher is at/before the retained-history floor -> inputs must be in the state anyway
		return nil
	}
	// Coverage recomputed against a baseline other than the producer's is meaningless, so the
	// monotonicity comparison below is skipped then, not FATALed (see recomputedAgainstForeignBaseline).
	if a.recomputedAgainstForeignBaseline(*a.pastCone.GetBaseline()) {
		return nil
	}
	a.vid.Unwrap(vertex.UnwrapOptions{Vertex: func(v *vertex.Vertex) {
		if err = a._checkMonotonicityOfInputTransactions(v); err != nil {
			return
		}
		err = a._checkMonotonicityOfEndorsements(v)
	}})
	if err != nil && !errors.Is(err, ErrAttacherTransientStaleState) {
		// not on the transient path: the caller polls it until the dependency's coverage is back
		err = fmt.Errorf("checkConsistencyBeforeWrapUp in attacher %s: %w\n---- attacher lines ----\n%s", a.name, err, a.dumpLinesString("       "))
	}
	return err
}

func (a *milestoneAttacher) _checkMonotonicityOfEndorsements(v *vertex.Vertex) (err error) {
	v.ForEachEndorsement(func(i byte, vidEndorsed *vertex.WrappedTx) bool {
		if vidEndorsed.IsBranchTransaction() {
			return true
		}
		lcEnd := vidEndorsed.GetLedgerCoverageP()
		if lcEnd == nil {
			// Endorsed vid was reattached during this attacher's lifetime — its coverage
			// was cleared and the new attacher hasn't restored it yet. Bail this milestone
			// without marking the (still-fine) consumer Bad. See ErrAttacherTransientStaleState.
			err = fmt.Errorf("%w: endorsed %s coverage cleared (reattached)", ErrAttacherTransientStaleState, vidEndorsed.IDShortString())
			return false
		}
		lcCalc := a.FinalLedgerCoverage(a.vid.Timestamp())
		if lcCalc < *lcEnd {
			diff := *lcEnd - lcCalc
			err = fmt.Errorf("ledger coverage should not decrease along endorsement.\nGot: LC(%s) at %s <= LC(%s) in %s. diff: %s",
				util.Th(lcCalc), a.vid.Timestamp().String(), util.Th(*lcEnd), vidEndorsed.IDShortString(), util.Th(diff))
			return false
		}
		return true
	})
	return
}

func (a *milestoneAttacher) _checkMonotonicityOfInputTransactions(v *vertex.Vertex) (err error) {
	setOfInputTransactions := v.SetOfInputTransactions()
	util.Assertf(len(setOfInputTransactions) > 0, "len(setOfInputTransactions)>0")

	setOfInputTransactions.ForEach(func(vidInp *vertex.WrappedTx) bool {
		if !vidInp.IsSequencerTransaction() || vidInp.IsBranchTransaction() || v.Slot() != vidInp.Slot() {
			// checking sequencer, non-branch inputs on the same slot
			return true
		}
		lc := vidInp.GetLedgerCoverageP()
		if lc == nil {
			// Input was reattached during this attacher's lifetime — its coverage
			// was cleared and the new attacher hasn't restored it yet. Bail this
			// milestone without marking the (still-fine) consumer Bad. See
			// ErrAttacherTransientStaleState.
			err = fmt.Errorf("%w: input %s coverage cleared (reattached)", ErrAttacherTransientStaleState, vidInp.IDShortString())
			return false
		}
		delta := a.CoverageDelta()
		lcCalc := a.FinalLedgerCoverage(a.vid.Timestamp(), delta)
		if lcCalc < *lc {
			diff := *lc - lcCalc
			err = fmt.Errorf("ledger coverage should not decrease along consumed transactions on the same slot.\nGot: delta(%s) at %s <= delta(%s) in %s. diff: %s",
				util.Th(lcCalc), a.vid.Timestamp().String(), util.Th(*lc), vidInp.IDShortString(), util.Th(diff))
			return false
		}
		return true
	})
	return
}

// enforceStemValues compares the deterministic values declared on the produced stem against what
// this attacher computed from its past cone (metadata-refactor §6 D1, §9.6). Any mismatch rejects
// the branch and logs the consolidated computed-vs-declared stem-values block.
//
// The declared values are the branch producer's, so a mismatch never halts the node: whoever can
// produce a branch could otherwise stop every node that attaches it. The two hard,
// snapshot-independent invariants — the resulting trie root (BaselineRoot of the successor) and
// TotalSupply — are still singled out on a real-time attachment (baseline strictly older than the
// branch, so the node's recomputation is authoritative): they are logged at error level with the
// full mutation set, because that is the signature of local non-determinism when it is this node
// and not the branch that is wrong. The two cases are told apart by who rejects: a hostile branch
// is rejected by every node, a non-deterministic node rejects every honest branch and its
// reliable branch stops advancing. Every other value (TotalCoverage, SlotInflation,
// FrozenCoverage, the counts) can also be perturbed by the transient detach/reattach race and
// only warns.
//
// BaselineRoot is checked only when the predecessor branch is known locally (skipped for a
// pre-snapshot / genesis baseline — nothing to compare against).
func (a *milestoneAttacher) enforceStemValues(stemLock *ledger.StemLock, dagDeltaData *ledger.DAGDeltaData, muts *multistate.Mutations) error {
	a.Assertf(a.vid.IsBranchTransaction(), "enforceStemValues: branch tx expected")

	delta := a.CoverageDelta()
	slotInflation := a.SlotInflation()
	supply := a.BaselineSupply() + slotInflation - freezeburn.BurnedAt(a.finals.baseline.Slot(), a.vid.Slot())
	totalCov := a.FinalLedgerCoverage(a.vid.Timestamp(), delta)
	a.Assertf(a.deltaValues != nil, "enforceStemValues: delta values not computed")
	numTx, numSeqTx, numSeq := a.deltaValues.NumTx, a.deltaValues.NumSeqTx, a.deltaValues.NumSeq
	// the oracle data is checked only when the stem commits to it: an absent element leaves it uncommitted
	oracleCommitment := oracle.Commitment(a.deltaValues.Oracle.Bytes())
	oracleMismatch := dagDeltaData.HasOracleCommitment && !bytes.Equal(oracleCommitment, dagDeltaData.OracleCommitment)
	// FrozenCoverage is the cumulative total of tokens frozen by delegations across all
	// sequencers, accumulated like supply: baseline value plus this slot's signed delta.
	frozenDelta := a.SequencerFrozenCoverageDelta()
	frozen := int64(a.BaselineFrozenCoverage()) + frozenDelta

	// BaselineRoot lives on the unconstrained DAGDeltaData tuple. Known-locally only.
	var baselineRootMismatch bool
	var localBaselineRoot []byte
	if bd := a.Branches().Get(a.finals.baseline); bd != nil && bd.Root != nil {
		localBaselineRoot = bd.Root.Bytes()
		baselineRootMismatch = !bytes.Equal(dagDeltaData.BaselineRoot, localBaselineRoot)
	}

	var supplyMismatch bool
	var mismatches []string
	add := func(name string, computed, declared any) {
		mismatches = append(mismatches, fmt.Sprintf("%s(computed=%v declared=%v)", name, computed, declared))
	}
	if baselineRootMismatch {
		add("BaselineRoot", fmt.Sprintf("%x", localBaselineRoot), fmt.Sprintf("%x", dagDeltaData.BaselineRoot))
	}
	// Safe-arithmetic sanity: the per-slot change and the accumulated total must both stay
	// within total supply (frozen tokens are a subset of supply).
	if frozenDelta > int64(supply) || frozenDelta < -int64(supply) || frozen < 0 || uint64(frozen) > supply {
		add("FrozenCoverageRange", fmt.Sprintf("delta=%d acc=%d supply=%s", frozenDelta, frozen, util.Th(supply)), util.Th(dagDeltaData.FrozenCoverage))
	}
	if uint64(frozen) != dagDeltaData.FrozenCoverage {
		add("FrozenCoverage", util.Th(frozen), util.Th(dagDeltaData.FrozenCoverage))
	}
	if slotInflation != stemLock.SlotInflation {
		add("SlotInflation", util.Th(slotInflation), util.Th(stemLock.SlotInflation))
	}
	if supply != stemLock.TotalSupply {
		supplyMismatch = true
		add("TotalSupply", util.Th(supply), util.Th(stemLock.TotalSupply))
	}
	if totalCov != stemLock.TotalCoverage {
		add("TotalCoverage", util.Th(totalCov), util.Th(stemLock.TotalCoverage))
	}
	if uint32(numTx) != dagDeltaData.NumConfirmedTransactions {
		add("NumConfirmedTransactions", numTx, dagDeltaData.NumConfirmedTransactions)
	}
	if uint32(numSeqTx) != dagDeltaData.NumSeqTransactions {
		add("NumSeqTransactions", numSeqTx, dagDeltaData.NumSeqTransactions)
	}
	if uint32(numSeq) != dagDeltaData.NumSeq {
		add("NumSeq", numSeq, dagDeltaData.NumSeq)
	}
	if oracleMismatch {
		if a.vid.Slot() >= OracleEnforcementSlot {
			add("OracleCommitment", fmt.Sprintf("%x", oracleCommitment), fmt.Sprintf("%x", dagDeltaData.OracleCommitment))
		} else {
			a.Log().Warnf("[oracle] branch %s commits to other oracle data than computed: computed=%x declared=%x; accepted before the enforcement slot %d",
				a.vid.IDShortString(), oracleCommitment, dagDeltaData.OracleCommitment, OracleEnforcementSlot)
		}
	}

	if len(mismatches) == 0 {
		return nil
	}

	// Consolidated stem-values block: node-computed vs stem-declared, for every checked value.
	block := lines.New("    ")
	block.Add("branch:                   %s", a.vid.IDShortString())
	block.Add("baseline:                 %s", a.finals.baseline.StringShort())
	block.Add("TotalSupply:              computed=%s declared=%s", util.Th(supply), util.Th(stemLock.TotalSupply))
	block.Add("TotalCoverage:            computed=%s declared=%s", util.Th(totalCov), util.Th(stemLock.TotalCoverage))
	block.Add("SlotInflation:            computed=%s declared=%s", util.Th(slotInflation), util.Th(stemLock.SlotInflation))
	block.Add("FrozenCoverage:           computed=%s declared=%s", util.Th(uint64(frozen)), util.Th(dagDeltaData.FrozenCoverage))
	block.Add("NumConfirmedTransactions: computed=%d declared=%d", numTx, dagDeltaData.NumConfirmedTransactions)
	block.Add("NumSeqTransactions:       computed=%d declared=%d", numSeqTx, dagDeltaData.NumSeqTransactions)
	block.Add("NumSeq:                   computed=%d declared=%d", numSeq, dagDeltaData.NumSeq)
	block.Add("BaselineRoot:             computed=%x declared=%x", localBaselineRoot, dagDeltaData.BaselineRoot)
	block.Add("OracleCommitment:         computed=%x declared=%x (committed=%v)", oracleCommitment, dagDeltaData.OracleCommitment, dagDeltaData.HasOracleCommitment)

	hardMismatch := (baselineRootMismatch || supplyMismatch) && a.finals.baseline.Slot() < a.vid.Slot()
	if hardMismatch {
		// Root divergence additionally needs the full mutation set to locate the divergent leaf.
		if baselineRootMismatch && muts != nil {
			block.Add("---- mutations ----")
			block.Append(muts.Sort().Lines("      "))
		}
		a.Log().Errorf("root/supply mismatch in branch %s [%s] -- branch rejected; if every branch fails here, this node is non-deterministic\n%s",
			a.vid.IDShortString(), strings.Join(mismatches, "; "), block.String())
	} else {
		a.Log().Warnf("stem-value mismatch in branch %s [%s]\n%s",
			a.vid.IDShortString(), strings.Join(mismatches, "; "), block.String())
	}
	return fmt.Errorf("branch %s rejected: %w [%s]",
		a.vid.IDShortString(), errStemValueMismatch, strings.Join(mismatches, "; "))
}

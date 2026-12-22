package attacher

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/lines"
)

// TraceTagBaseline traces how a sequencer milestone's baseline is resolved and how it is then
// compared against endorsed branches. Enable with 'baseline' in the node's trace_tags to diagnose
// "conflicting branch endorsement": the invariant is that a milestone whose BaselineDirection is a
// branch B must resolve to B itself, and both floor-substituting paths below can break it.
const TraceTagBaseline = "baseline"

// lazyProvidedBaseline renders a possibly-nil floor for TraceTagBaseline without dereferencing it
// at call sites; Tracef evaluates it only when the tag is enabled.
func lazyProvidedBaseline(id *base.TransactionID) func() any {
	return func() any {
		if id == nil {
			return "none"
		}
		return id.StringShort()
	}
}

// newPastConeAttacher creates the base attacher. A non-nil baseline (provided via AttachTxID(WithBaselineFloor)
// and carried on the vid) is kept as a FLOOR (a.providedBaseline) that bounds baseline solidification; it
// does NOT pre-set the determined baseline — solidifyBaseline still runs and finds the real one.
func newPastConeAttacher(env Environment, tip *vertex.WrappedTx, txTs base.LedgerTime, name string, baseline *base.TransactionID) attacher {
	util.Assertf(txTs != base.LedgerTime{}, "newPastConeAttacher: txTs must be a non-zero value")

	ret := attacher{
		Environment:      env,
		Library:          ledger.L(txTs.Slot),
		name:             name,
		pokeMe:           func(_ *vertex.WrappedTx) {},
		pastCone:         vertex.NewPastCone(env, tip, txTs, name),
		providedBaseline: baseline,
	}
	// default effective budget is the hard ledger-constant cap; the incremental attacher may lower it
	ret.costBudget = ret.Library.AttachmentCostBudget
	// wire the live branch index in: the past cone needs it for the stale-S- safety net
	ret.pastCone.SetBranches(env.Branches())
	// default: use committing state reader (triggers lazy DB commit for pending branches).
	// IncrementalAttacher overrides this with virtual state reader.
	ret.getBaselineStateReader = func(id base.TransactionID) multistate.StateReader {
		return ret.Branches().GetStateReaderForTheBranch(id)
	}
	return ret
}

func (a *attacher) Name() string {
	return a.name
}

func (a *attacher) BaselineSugaredStateReader() multistate.SugaredStateReader {
	branchID := a.pastCone.GetBaseline()
	if branchID == nil {
		return multistate.SugaredStateReader{}
	}
	return multistate.MakeSugared(a.Branches().GetStateReaderForTheBranch(*branchID))
}

func (a *attacher) baselineStateReader() multistate.StateReader {
	branchID := a.pastCone.GetBaseline()
	if branchID == nil {
		return nil
	}
	return a.getBaselineStateReader(*branchID)
}

func (a *attacher) setError(err error) {
	a.err = err
}

// canBeBaselineOf tells whether a branch may serve as the baseline of a transaction. A branch sits at
// tick 0 of its slot, so a baseline never follows its transaction in ledger time. A LATER branch already
// contains the transaction itself: validating against it finds the transaction's own inputs spent and
// rejects it as a double spend, marking a valid, committed transaction Bad forever.
func canBeBaselineOf(branchID base.TransactionID, txid base.TransactionID) bool {
	return branchID.Slot() <= txid.Slot()
}

// floorCanBeBaselineOf tells whether the floor of the attacher that needs this transaction may serve as
// its baseline: also a floor of a later slot, when it does not contain the transaction (the only hazard
// canBeBaselineOf guards against). Against its own older baseline, a dependency of a restarted node
// re-walks history the floor already commits, slot by slot (kb/restart_rebuild.md); a dependency failing
// against a later floor is attached again against its own (failedOnLaterFloor).
func (a *attacher) floorCanBeBaselineOf(floor, txid base.TransactionID) bool {
	return canBeBaselineOf(floor, txid) || !a.Branches().BranchKnowsTransaction(floor, txid)
}

// solidifyBaselineUnwrapped directs the attachment process down the MemDAG to reach the deterministically known baseline state
// for a sequencer milestone. Existence of it is guaranteed by the ledger constraints.
// Returns the resolved baseline, or nil when the baseline is not determined yet and the caller must wait.
// It is the resolution of THIS call that is returned: a floor pre-recorded on the vid by
// AttachTxID(WithBaselineFloor) is a bound for the backward pull, never a resolution, and must not be
// mistaken for one.
// Special edge case: when the baseline branch is before the snapshot state, it has to be taken into account if
// it can be used as a baseline or not
func (a *attacher) solidifyBaselineUnwrapped(v *vertex.Vertex, vidUnwrapped *vertex.WrappedTx) (baselineID *base.TransactionID, ok bool) {
	// determine the baseline
	baselineDirectionID, err := v.BaselineDirection()
	if err != nil {
		a.setError(err)
		return nil, false
	}
	util.Assertf(baselineDirectionID != base.TransactionID{}, "baselineDirectionID!=base.TransactionID()")

	a.Tracef(TraceTagBaseline, "solidify %s: direction %s (isBranch=%v), floor %s",
		vidUnwrapped.IDShortString, baselineDirectionID.StringShort,
		baselineDirectionID.IsBranchTransaction(), lazyProvidedBaseline(a.providedBaseline))

	resolved := func(branchID base.TransactionID, substituted bool) (*base.TransactionID, bool) {
		if substituted && vidUnwrapped.Slot() > branchID.Slot() {
			// A floor stands in for a baseline only for a transaction no newer than the floor: the
			// snapshot boundary of kb/dag_semantics.md. A newer one would escape the coverage checks
			// on this node alone, so it gets no verdict here.
			a.setError(fmt.Errorf("%w: %s resolves to floor %s of an older slot",
				ErrBaselineBelowFloor, vidUnwrapped.IDShortString(), branchID.StringShort()))
			return nil, false
		}
		vidUnwrapped.SetBaselineBranchIDNoLock(util.Ref(branchID))
		if substituted {
			vidUnwrapped.SetBaselineSubstitutedNoLock()
		}
		return util.Ref(branchID), true
	}

	if floorBranchID, ok := a.Branches().EarliestStateKnowsTransaction(baselineDirectionID); ok {
		// floor substitution #1: the direction is already committed at the retained-history floor.
		// Unless the direction is that floor branch itself, the producer's baseline was older, which
		// resolved admits only for a transaction no newer than the floor.
		a.Tracef(TraceTagBaseline, "solidify %s: RESOLVED %s via earliest-state floor (direction %s)",
			vidUnwrapped.IDShortString, floorBranchID.StringShort, baselineDirectionID.StringShort)
		return resolved(floorBranchID, floorBranchID != baselineDirectionID)
	}
	if !baselineDirectionID.IsSequencerTransaction() {
		// a non-sequencer transaction never gets a baseline of its own, so outside the retained-history
		// floor it cannot be a direction: the attacher would wait on it until the memDAG TTL
		a.setError(fmt.Errorf("baseline direction %s is not a sequencer transaction", baselineDirectionID.StringShort()))
		return nil, false
	}

	dirOpts := []AttachTxOption{
		WithInvokedBy(a.name),
		WithAttachmentDepth(childAttachmentDepth(vidUnwrapped.GetAttachmentDepthNoLock(), baselineDirectionID)),
	}
	if a.providedBaseline != nil {
		// propagate the floor down the baseline-direction chain so each predecessor's solidification is
		// likewise bounded by the committed frontier
		dirOpts = append(dirOpts, WithBaselineFloor(*a.providedBaseline))
	}
	baselineDirection := AttachTxID(baselineDirectionID, a, dirOpts...)
	a.pastCone.MarkVertexKnown(baselineDirection)

	switch baselineDirection.GetTxStatus() {
	case vertex.Good:
		// in case the baseline is already detached, we provide a reattach function for the branch
		baseline, ok := baselineDirection.BaselineBranch()
		if !ok {
			// a Good vertex without a baseline is a transaction marked Good from the retained-history
			// floor, which has moved on since; it cannot give this milestone a baseline
			a.setError(fmt.Errorf("baseline is not known for the Good baseline direction %s", baselineDirectionID.StringShort()))
			return nil, false
		}

		// A branch is its own baseline, so a branch direction must resolve to itself. If it does
		// not, the direction vid is handing back a floor pre-set by AttachTxID(WithBaselineFloor)
		// instead of a solidified baseline.
		a.Tracef(TraceTagBaseline, "solidify %s: RESOLVED %s via Good direction %s%s",
			vidUnwrapped.IDShortString, baseline.StringShort, baselineDirectionID.StringShort,
			func() any {
				if baselineDirectionID.IsBranchTransaction() && baseline != baselineDirectionID {
					return " !! BRANCH DIRECTION DID NOT RESOLVE TO ITSELF"
				}
				return ""
			})

		// a baseline inherited from a direction that was itself resolved to a floor is a floor too
		return resolved(baseline, baselineDirection.BaselineSubstituted())

	case vertex.Bad:
		// the error is inherited verbatim, so downstream logs show an ancestor's failure
		a.Tracef(TraceTagBaseline, "solidify %s: direction %s is BAD, inheriting error: %v",
			vidUnwrapped.IDShortString, baselineDirectionID.StringShort,
			func() any { return baselineDirection.GetError() })
		a.setError(baselineDirection.GetError())
		return nil, false

	case vertex.Undefined:
		// Floor bound: if the (not-yet-Good) direction is already committed in the provided floor baseline,
		// stop the backward pull at the committed frontier and adopt the floor as the baseline instead of
		// fully attaching the committed predecessor (kb/restart_rebuild.md). Only a floor no older than the
		// dependency serves, and only when it does not contain it (floorCanBeBaselineOf): for a dependency
		// newer than the floor, its own baseline is reachable through its direction, and adopting the floor
		// would spare it the coverage checks on a node that met it first as a dependency.
		if a.providedBaseline != nil && vidUnwrapped.Slot() <= a.providedBaseline.Slot() &&
			a.floorCanBeBaselineOf(*a.providedBaseline, vidUnwrapped.ID()) &&
			a.Branches().BranchKnowsTransaction(*a.providedBaseline, baselineDirectionID) {
			// floor substitution #2: adopt the caller's floor instead of the direction's own baseline
			a.Tracef(TraceTagBaseline, "solidify %s: RESOLVED %s via provided-baseline floor (direction %s, isBranch=%v)",
				vidUnwrapped.IDShortString, a.providedBaseline.StringShort,
				baselineDirectionID.StringShort, baselineDirectionID.IsBranchTransaction())
			if a.providedBaseline.Slot() > vidUnwrapped.Slot() {
				a.IncCounter("floor_baseline")
			}
			return resolved(*a.providedBaseline, true)
		}
		// baseline still undetermined — the attacher waits/pulls baselineDirection
		a.Tracef(TraceTagBaseline, "solidify %s: direction %s UNDEFINED, pulling",
			vidUnwrapped.IDShortString, baselineDirectionID.StringShort)
		a.reviveIfAbandoned(baselineDirection)
		return nil, a.pullIfNeeded(baselineDirection)
	}
	panic("wrong vertex state")
}

// depAttachOpts builds AttachTxID options for a dependency reached during past-cone traversal. For a
// non-branch sequencer dependency it propagates the attacher's baseline as a FLOOR (WithBaselineFloor), so the
// dependency's own baseline solidification is bounded by the committed frontier (a predecessor committed
// in the floor is terminal) instead of re-solidifying the whole backward chain. The dependency still
// determines its own real baseline, which may be a newer branch than the floor.
func (a *attacher) depAttachOpts(parentVid *vertex.WrappedTx, depID base.TransactionID) []AttachTxOption {
	opts := []AttachTxOption{
		WithInvokedBy(a.name),
		WithAttachmentDepth(childAttachmentDepth(parentVid.GetAttachmentDepthNoLock(), depID)),
	}
	if bl := a.pastCone.GetBaseline(); bl != nil && depID.IsSequencerTransaction() && !depID.IsBranchTransaction() {
		opts = append(opts, WithBaselineFloor(*bl))
	}
	return opts
}

// attachVertexNonBranch attaches a non-branch vertex by traversing its past cone.
// Uses RUnwrap (read lock) first for all cases. Escalates to Unwrap (write lock) only
// for Undefined non-sequencer vertices that need mutation (referencing deps + validation).
// This eliminates write lock contention on overlapping past cones between concurrent attachers.
func (a *attacher) attachVertexNonBranch(vid *vertex.WrappedTx) (ok bool) {
	a.Assertf(!vid.IsBranchTransaction(), "!vid.IsBranchTransaction(): %s", vid.IDShortString)

	if a.pastCone.IsKnownDefined(vid) {
		return true
	}

	needWriteLock := false
	defined := false
	undefinedSeq := false

	// Step 1: RUnwrap — read lock first for all cases
	vid.RUnwrap(vertex.UnwrapOptions{
		Vertex: func(v *vertex.Vertex) {
			switch vid.GetTxStatusNoLock() {
			case vertex.Undefined:
				if vid.IsSequencerTransaction() {
					// don't go deeper for undefined sequencers
					undefinedSeq = true
					ok = true
					return
				}
				// FlagVertexConstraintsValid is monotonic (once set, never cleared).
				// If set, the vertex is immutable — read-only traversal is safe under read lock.
				if vid.FlagsUpNoLock(vertex.FlagVertexConstraintsValid) {
					ok = a.attachVertexUnwrapped(v, vid)
					if ok && a.allInputsDefined(v) && a.allEndorsementsDefined(v) {
						defined = true
					}
				} else {
					// Needs write access for referencing deps + validation
					needWriteLock = true
					ok = true
				}

			case vertex.Good:
				// Only sequencer transactions become Good. Non-seq are either Undefined or Bad.
				// Merge the PastConeBase if available. If nil (snapshot path or GC),
				// handle based on InTheState status.
				pcb := vid.GetPastConeNoLock()
				if pcb != nil {
					if !a.pastCone.MergePastCone(pcb, a.Branches()) {
						a.setError(fmt.Errorf("conflicting baselines %s and %s", a.pastCone.GetBaseline().StringShort(), vid.IDShortString()))
						return
					}
					ok = true
					defined = true
				} else if a.pastCone.IsInTheState(vid) {
					// InTheState with nil PastConeBase: safe — state boundary, subtree is committed
					ok = true
					defined = true
				} else {
					// NOT InTheState, nil PastConeBase (snapshot path or FlagVertexIgnoreAbsenceOfPastCone).
					// The subtree is needed but missing — do NOT mark Defined.
					// Check baseline compatibility, then trigger reattachment or return error.
					if baseline := a.pastCone.GetBaseline(); baseline != nil {
						if vidBaseline := vid.GetBaselineBranchIDNoLock(); vidBaseline != nil {
							if !a.branchesCompatible(baseline, vidBaseline) {
								a.setError(fmt.Errorf("incompatible baseline for vertex %s with nil PastConeBase: attacher baseline %s vs vertex baseline %s",
									vid.IDShortString(), baseline.StringShort(), vidBaseline.StringShort()))
								return
							}
						}
					}
					if a.onDetachedVertex != nil {
						a.Log().Infof("REATTACH (nil PastCone) triggered for %s by attacher %s", vid.IDShortString(), a.name)
						a.onDetachedVertex(vid, v.Transaction)
					} else {
						a.setError(fmt.Errorf("attacher %s: vertex %s has nil PastConeBase and is not InTheState", a.name, vid.IDShortString()))
						return
					}
					ok = true
					// defined remains false — poke will be registered
				}

			case vertex.Bad:
				a.setError(vid.GetErrorNoLock())

			default:
				a.Log().Fatalf("inconsistency: wrong tx status")
			}
		},
		DetachedVertex: func(v *vertex.DetachedVertex) {
			if a.onDetachedVertex != nil {
				a.onDetachedVertex(vid, v.Transaction)
				ok = true // not defined — poke will be registered below
			} else {
				a.setError(fmt.Errorf("attacher %s: detached vertex %s: dependency unavailable", a.name, vid.IDShortString()))
			}
		},
		VirtualTx: func(_ *vertex.VirtualTransaction) {
			ok = true
		},
	})

	if !ok {
		a.Assertf(a.err != nil, "a.err != nil: %s", vid.IDShortString())
		return
	}
	if undefinedSeq {
		// outside the read lock: revival takes the vertex's lock
		a.reviveIfAbandoned(vid)
	}

	// Step 2: Escalate to write lock only for Undefined non-seq that needs mutation
	if needWriteLock {
		vid.Unwrap(vertex.UnwrapOptions{
			Vertex: func(v *vertex.Vertex) {
				// Re-check: another attacher may have validated between RUnwrap release and Unwrap acquire.
				// FlagVertexConstraintsValid is monotonic, so if true now, vertex is immutable.
				if vid.FlagsUpNoLock(vertex.FlagVertexConstraintsValid) {
					ok = a.attachVertexUnwrapped(v, vid)
					if ok && a.allInputsDefined(v) && a.allEndorsementsDefined(v) {
						defined = true
					}
					return
				}
				// Still Undefined — do the write work (reference deps + validate)
				ok = a.attachVertexUnwrapped(v, vid)
				if ok && vid.FlagsUpNoLock(vertex.FlagVertexConstraintsValid) && a.allInputsDefined(v) && a.allEndorsementsDefined(v) {
					defined = true
				}
			},
			DetachedVertex: func(v *vertex.DetachedVertex) {
				// Race: converted between RUnwrap and Unwrap
				if a.onDetachedVertex != nil {
					a.onDetachedVertex(vid, v.Transaction)
					ok = true
				} else {
					a.setError(fmt.Errorf("attacher %s: detached vertex %s: dependency unavailable", a.name, vid.IDShortString()))
					ok = false
				}
			},
			VirtualTx: func(_ *vertex.VirtualTransaction) {
				ok = true
			},
		})
		if !ok {
			a.Assertf(a.err != nil, "a.err != nil: %s", vid.IDShortString())
			return
		}
	}

	if defined {
		a.pastCone.SetFlagsUp(vid, vertex.FlagPastConeVertexDefined)
	} else if a.pokeMe != nil {
		a.pokeMe(vid)
	}
	return
}

// reviveIfAbandoned restarts the attachment of a milestone dependency whose attacher gave up without a
// verdict, at the memDAG TTL or at a pull deadline. Nothing else attaches it again: without this, the dependent and every later milestone
// built on it wait on it until abandoned in turn, and a node catching up never catches up. Restarted at
// most once per pull deadline per attacher, so a dependency whose attacher gives up again at once is not
// restarted on every pass.
func (a *attacher) reviveIfAbandoned(vid *vertex.WrappedTx) {
	if a.onDetachedVertex == nil || !isAbandonedMilestone(vid) {
		return
	}
	if syncModeShedsRevival(vid.ID()) {
		return
	}
	repeatPullAfter, maxPullAttempts := a.TxPullParameters()
	if last, already := a.revived[vid]; already && time.Since(last) < time.Duration(maxPullAttempts)*repeatPullAfter {
		return
	}
	tx := vid.GetTransaction()
	if tx == nil {
		return
	}
	if a.revived == nil {
		a.revived = make(map[*vertex.WrappedTx]time.Time)
	}
	a.revived[vid] = time.Now()
	a.onDetachedVertex(vid, tx)
}

// attachVertexUnwrapped: vid corresponds to the vertex v
// it solidifies vertex by traversing the past cone down to rooted outputs or undefined Vertices
// Repetitive calling of the function reaches all past vertices down to the rooted outputs
// The exit condition of the loop: fully determined states of the vertices in the past cone.
// It results in all vertices are vertex.Good
// Otherwise, repetition reaches vertex.Bad vertex and exits
// Returns OK (== not bad)
//
// Solidification attack prevention:
//   - Parameter 'depth' is incremented with every call to 'attachVertexUnwrapped'
//   - Upon reaching constant limit, function returns failed transaction duo to recursions depth.
//     This trick prevents unbounded chains of non-sequencer transactions in the past cone: an attack vector
//   - this is deterministic, i.e. same on all nodes
func (a *attacher) attachVertexUnwrapped(v *vertex.Vertex, vidUnwrapped *vertex.WrappedTx) (ok bool) {
	a.Assertf(!v.IsSequencerTransaction() || a.pastCone.GetBaseline() != nil, "!v.Tx.IsSequencerTransaction() || a.baseline != nil in %s", v.IDShortString)

	if vidUnwrapped.GetTxStatusNoLock() == vertex.Bad {
		a.setError(vidUnwrapped.GetErrorNoLock())
		a.Assertf(a.err != nil, "a.err != nil")
		return false
	}

	a.Assertf(!util.IsNil(a.BaselineSugaredStateReader), "!util.IsNil(a.BaselineSugaredStateReader)")

	// --  attach endorsements if needed (results in recursion)

	if !a.allEndorsementsDefined(v) {
		// depth-first along endorsements
		if !a.attachEndorsements(v, vidUnwrapped) { // <<< recursive
			// not ok -> leave attacher
			a.Assertf(a.err != nil, "a.err != nil")
			return false
		}
	}

	// --  attach inputs if needed (results in recursion)

	if !a.allInputsDefined(v) {
		if !a.attachInputs(v, vidUnwrapped) {
			a.Assertf(a.err != nil, "a.err!=nil")
			return false
		}
	}

	if a.allInputsDefined(v) {
		if !v.IsSequencerTransaction() {
			if !a.finalTouchNonSequencer(v, vidUnwrapped) {
				a.Assertf(a.err != nil, "a.err!=nil")
				return false
			}
		}
	}
	return true
}

// finalTouchNonSequencer finishes validation of non-sequencer transactions
func (a *attacher) finalTouchNonSequencer(v *vertex.Vertex, vid *vertex.WrappedTx) (ok bool) {
	a.Assertf(!vid.IsSequencerTransaction(), "non-sequencer tx expected, got %s", vid.IDShortString)

	glbFlags := vid.FlagsNoLock()
	if !glbFlags.FlagsUp(vertex.FlagVertexConstraintsValid) {
		// in either case, for non-sequencer transaction validation makes attachment
		// finished and transaction ready to be pruned from the memDAG
		vid.SetFlagsUpNoLock(vertex.FlagVertexTxAttachmentFinished)

		// constraints are not validated yet
		if err := a.validateVertex(v); err != nil {
			a.LogTx(time.Now(), fmt.Sprintf("validation failed: '%v'", err), v.ID())

			v.UnReferenceDependencies()
			a.setError(err)
			return false
		}
		a.LogTx(time.Now(), "validation OK", v.ID())
		// mark transaction validated
		vid.SetFlagsUpNoLock(vertex.FlagVertexConstraintsValid)

		a.PokeAllWith(vid)
	}
	glbFlags = vid.FlagsNoLock()
	a.Assertf(glbFlags.FlagsUp(vertex.FlagVertexConstraintsValid), "glbFlags.FlagsUp(vertex.FlagConstraintsValid)")

	// non-sequencer, all inputs solid, constraints valid -> we can mark it 'defined' in the attacher
	a.pastCone.SetFlagsUp(vid, vertex.FlagPastConeVertexDefined)
	return true
}

func (a *attacher) validateVertex(v *vertex.Vertex) (err error) {
	start := time.Now()
	if err = v.ValidateConstraints(); err == nil {
		a.EvidenceTxValidationStats(time.Since(start), v.NumInputs(), v.NumProducedOutputs())
	}
	return
}

// refreshDependencyStatus ensures it is known in the past cone, checks in the state status, pulls if needed
func (a *attacher) refreshDependencyStatus(vidDep *vertex.WrappedTx) (ok bool) {
	if vidDep.GetTxStatus() == vertex.Bad {
		a.setError(vidDep.GetError())
		return false
	}
	a.pastCone.MarkVertexKnown(vidDep)
	a.defineInTheStateStatus(vidDep)

	// Fail-fast budget check: immediately bail if the attachment cost budget is exceeded.
	// This prevents an attacker from making the attacher traverse a huge past cone before failing.
	if !a.checkAttachmentCostBudget() {
		return false
	}

	// Build-budget deadline (incremental/proposal attacher only): bail if the wall-clock budget is
	// spent. Defense-in-depth behind the cost budget and no-pull, guaranteeing the build returns even
	// when descent over already-materialized vertices is slow (trie/DB I/O contention).
	if !a.buildDeadline.IsZero() && time.Now().After(a.buildDeadline) {
		a.setError(fmt.Errorf("attachment build budget deadline exceeded"))
		return false
	}

	if !a.pullIfNeeded(vidDep) {
		return false
	}
	return true
}

// checkAttachmentCostBudget enforces total attachment cost = directly-reachable past-cone cost + seqTxCost
// against the effective budget. Identical logic for both attacher types (equal enforcement); only the budget
// value and the reaction to failure differ. Called from refreshDependencyStatus right after a dependency's
// cost is added, so it fails fast at the exact traversal step the addition crosses the budget.
func (a *attacher) checkAttachmentCostBudget() bool {
	totalCost := a.pastCone.AttachmentCost() + a.seqTxCost
	if totalCost > a.costBudget {
		a.setError(fmt.Errorf("%w: budget=%d, pastCone=%d, seqTx=%d",
			ErrAttachmentBudgetExceeded, a.costBudget, a.pastCone.AttachmentCost(), a.seqTxCost))
		return false
	}
	return true
}

// defineInTheStateStatus checks if dependency is in the baseline state and marks it correspondingly, if possible.
// For non-sequencer transactions not in the state, it also adds attachment cost tracking.
//
// A positive "in the state" result is monotonic: if a tx is in baseline B1's state, it is in
// any descendant B2's state. A negative result is NOT monotonic: a tx absent from B1's state
// may be present in descendant B2's state. Therefore, when CheckedInTheState is already set
// (possibly from a PastConeBase merge that used an older baseline), we trust positives but
// re-check negatives against the current baseline.
func (a *attacher) defineInTheStateStatus(vid *vertex.WrappedTx) {
	a.Assertf(a.pastCone.IsKnown(vid), "a.pastCone.IsKnown(vid): %s", vid.IDShortString)
	a.Assertf(a.pastCone.GetBaseline() != nil, "a.baseline != nil")

	flags := a.pastCone.Flags(vid)
	if flags.FlagsUp(vertex.FlagPastConeVertexCheckedInTheState) {
		if flags.FlagsUp(vertex.FlagPastConeVertexInTheState) {
			return // positive is monotonic — always valid for descendant baselines
		}
		// Negative "not in the state" may be stale from a merge with an older baseline.
		// Re-check against the current baseline; only upgrade, never downgrade.
		baselineID := *a.pastCone.GetBaseline()
		txid := vid.ID()
		if a.Branches().BranchKnowsTransaction(baselineID, txid) {
			a.pastCone.UpgradeToInTheState(vid)
		}
		return
	}

	baselineID := *a.pastCone.GetBaseline()
	txid := vid.ID()

	if a.Branches().BranchKnowsTransaction(baselineID, txid) {
		a.pastCone.SetFlagsUp(vid, vertex.FlagPastConeVertexCheckedInTheState|vertex.FlagPastConeVertexInTheState|vertex.FlagPastConeVertexDefined)
	} else {
		// Not in the state — provisionally; may be upgraded later by a re-check. A txID record is
		// retained as long as the tx has any unspent output, so a committed dependency reached via
		// a surviving output always reads as known here; only a never-committed tx (or a
		// fully-consumed one beyond its retention horizon, unreachable in forward attachment) lands
		// here. No trust-by-age: txIDs are collision-free, so a wrongly-forgotten commit cannot be
		// re-solidified. See kb/archive/shipped/txid_ttl_tiered.md.
		a.pastCone.MarkVertexNotInTheState(vid)
	}
}

func (a *attacher) attachEndorsements(v *vertex.Vertex, vid *vertex.WrappedTx) (ok bool) {
	if a.allEndorsementsDefined(v) {
		return true
	}
	for i := range v.Endorsements {
		if !a.attachEndorsement(v, vid, byte(i)) {
			return false
		}
	}
	return true
}

func (a *attacher) attachEndorsement(v *vertex.Vertex, vidUnwrapped *vertex.WrappedTx, index byte) bool {
	vidEndorsed := v.Endorsements[index]
	if vidEndorsed == nil {
		endorsedID := v.MustEndorsementAt(index)
		vidEndorsed = AttachTxID(endorsedID, a, a.depAttachOpts(vidUnwrapped, endorsedID)...)
		v.ReferenceEndorsement(index, vidEndorsed)
	}
	a.Assertf(vidEndorsed != nil, "vidEndorsed!=nil")

	return a.attachEndorsementDependency(vidEndorsed)
}

func (a *attacher) attachEndorsementDependency(vidEndorsed *vertex.WrappedTx) bool {
	if !a.refreshDependencyStatus(vidEndorsed) {
		return false
	}
	if vidEndorsed.IsBranchTransaction() {
		// The endorsed branch must BE the baseline, or lie on its lineage: when the branch this tx
		// endorses is below the retained-history floor (a fresh start from a snapshot), baseline
		// solidification substitutes the floor branch, and the endorsed branch is then committed in
		// the baseline state, which is a superset of its own. Any other mismatch means baseline
		// resolution picked a different lineage than the one this tx endorses (see TraceTagBaseline).
		if vidEndorsed.ID() != *a.pastCone.GetBaseline() && !a.pastCone.IsInTheState(vidEndorsed) {
			a.Tracef(TraceTagBaseline, "endorsement CONFLICT in %s: endorsed %s != baseline %s",
				a.name, vidEndorsed.IDShortString, a.pastCone.GetBaseline().StringShort)
			a.setError(fmt.Errorf("conflicting branch endorsement %s", vidEndorsed.IDShortString()))
			return false
		}
		a.Tracef(TraceTagBaseline, "endorsement OK in %s: branch %s is the baseline or committed in it",
			a.name, vidEndorsed.IDShortString)
		a.Assertf(a.pastCone.IsKnownDefined(vidEndorsed), "expected to be 'defined': %s", vidEndorsed.IDShortString)
		return true
	}
	return a.attachVertexNonBranch(vidEndorsed)
}

func (a *attacher) attachInput(v *vertex.Vertex, vidUnwrapped *vertex.WrappedTx, inputIdx byte) bool {
	oid := v.MustInputAt(inputIdx)

	vidDep := v.Inputs[inputIdx]

	if vidDep == nil {
		inputID := oid.TransactionID()
		vidDep = AttachTxID(inputID, a, a.depAttachOpts(vidUnwrapped, inputID)...)
		v.ReferenceInput(inputIdx, vidDep)
	}
	a.Assertf(vidDep != nil, "vidDep!=nil")

	// Register the consumer edge before the dependency-readiness check. Conflict detection
	// (_checkVertex) and Mutations read double-spends and DELs from the producer side, so the
	// producer's consumed map must record every spender. If AddConsumer sat after the
	// refreshDependencyStatus early-return, a spender attaching while its input is not yet solid
	// would return here without registering, and once the input becomes Defined the spender's
	// re-attach short-circuits (allInputsDefined in attachVertexUnwrapped skips attachInputs) —
	// so the edge would never be recorded. With the edge missing, a double-spend of that output
	// is invisible to CheckConflicts and rides into the branch delta, over-creating by the
	// doubly-consumed amount. AddConsumer needs only the referenced producer and the output
	// index (both available now); it does not require the input to be solid. Idempotent.
	vidDep.AddConsumer(oid.Index(), vidUnwrapped)

	if !a.refreshDependencyStatus(vidDep) {
		return false
	}

	wOut := vertex.WrappedOutput{
		VID:   vidDep,
		Index: oid.Index(),
	}
	return a.attachOutput(wOut)
}

func (a *attacher) attachInputs(v *vertex.Vertex, vidUnwrapped *vertex.WrappedTx) (ok bool) {
	if a.allInputsDefined(v) {
		return true
	}
	for i := range v.Inputs {
		if !a.attachInput(v, vidUnwrapped, byte(i)) {
			a.Assertf(a.err != nil, "a.err!=nil in %s, idx %d", a.name, i)
			return false
		}
	}
	return true
}

func (a *attacher) allInputsDefined(v *vertex.Vertex) bool {
	for _, vidInp := range v.Inputs {
		if vidInp == nil {
			return false
		}
		if !a.pastCone.IsKnownDefined(vidInp) {
			return false
		}
	}
	return true
}

// checkOutputInTheState expects the produced UTXO ChainID of the transaction is in the state.
// If it is not, sets an error that UTXO is already consumed
func (a *attacher) checkOutputInTheState(vid *vertex.WrappedTx, inputID base.OutputID) bool {
	a.Assertf(a.pastCone.IsInTheState(vid), "a.pastCone.IsInTheState(wOut.VID)")
	rdr := a.baselineStateReader()
	if rdr == nil {
		// Same missing-baseline-state condition as the past-cone checks: no verdict, not BAD, since the
		// state is absent on this node only. Not reached through the known expiry path — an input rooted
		// in the baseline commits a pending baseline on first touch (GetStateReaderForTheBranch), so the
		// baseline cannot expire underneath this check — but classified uniformly, so a future change
		// cannot turn it into an unwarranted BAD verdict.
		a.setError(fmt.Errorf("%w: baseline reader unavailable for input %s", vertex.ErrBaselineStateNotAvailable, inputID.StringShort()))
		return false
	}
	o, err := multistate.GetOutputWithIDFromStateReader(rdr, inputID)
	if errors.Is(err, multistate.ErrNotFound) {
		baselineStr := "<none>"
		if baselineID := a.pastCone.GetBaseline(); baselineID != nil {
			baselineStr = baselineID.StringShort()
		}
		a.setError(fmt.Errorf("checkOutputInTheState: output %s is already consumed in the baseline %s",
			inputID.StringShort(), baselineStr))
		return false
	}
	a.AssertNoError(err)
	vid.MustEnsureOutput(o.Output, o.ID.Index())
	return true
}

func (a *attacher) attachOutput(wOut vertex.WrappedOutput) bool {
	if !wOut.ValidID() {
		return false
	}
	a.Assertf(a.pastCone.IsKnown(wOut.VID), "a.pastCone.IsKnown(wOut.VID)")

	if a.pastCone.IsInTheState(wOut.VID) {
		// transaction is marked 'is in the state, aka 'rooted'
		if !a.checkOutputInTheState(wOut.VID, wOut.DecodeID()) {
			// output is not in the state -> is consumed
			return false
		}
	}
	// output is available in the baseline state
	if a.pastCone.Flags(wOut.VID).FlagsUp(vertex.FlagPastConeVertexDefined) {
		return true
	}
	// not marked yet as defined
	if wOut.VID.IsBranchTransaction() {
		// if it is on the branch tx, it must be marked as defined
		a.pastCone.SetFlagsUp(wOut.VID, vertex.FlagPastConeVertexDefined)
		return true
	}
	// not defined, not branch, not in the state or unknown
	return a.attachVertexNonBranch(wOut.VID)
}

func (a *attacher) branchesCompatible(branchID1, branchID2 *base.TransactionID) bool {
	a.Assertf(branchID1 != nil && branchID2 != nil, "branchID1 != nil && branchID2 != nil")
	a.Assertf(branchID1.IsBranchTransaction() && branchID2.IsBranchTransaction(), "branchID1.IsBranchTransaction() && branchID2.IsBranchTransaction()")

	switch {
	case *branchID1 == *branchID2:
		return true
	case branchID1.Slot() == branchID2.Slot():
		// two different branches on the same slot conflicts
		return false
	case branchID1.Slot() < branchID2.Slot():
		return a.Branches().BranchKnowsTransaction(*branchID2, *branchID1)
		//return multistate.BranchKnowsTransaction(*branchID2, *branchID1, func() common.KVReader { return a.StateStore() })
	default:
		return a.Branches().BranchKnowsTransaction(*branchID1, *branchID2)
		//return multistate.BranchKnowsTransaction(*branchID1, *branchID2, func() common.KVReader { return a.StateStore() })
	}
}

// setBaseline sets baseline, references it from the attacher
// For sequencer transaction baseline will be on the same slot, for branch transactions it can be further in the past
func (a *attacher) setBaseline(baselineID *base.TransactionID) {
	a.Assertf(baselineID.IsBranchTransaction(), "setBaseline: baselineVID.IsBranchTransaction()")
	a.pastCone.SetBaseline(baselineID)
}

// dumpLines beware deadlocks
func (a *attacher) dumpLines(prefix ...string) *lines.Lines {
	ret := lines.New(prefix...)
	ret.Add("attacher %s", a.name).
		Add("   baseline: %s", a.pastCone.GetBaseline().StringShort()).
		Add("   Past cone:").
		Append(a.pastCone.Lines(prefix...))
	return ret
}

func (a *attacher) dumpLinesString(prefix ...string) string {
	return a.dumpLines(prefix...).String()
}

func (a *attacher) allEndorsementsDefined(v *vertex.Vertex) bool {
	for _, vid := range v.Endorsements {
		if vid == nil {
			return false
		}
		if !a.pastCone.IsKnownDefined(vid) {
			return false
		}
	}
	return true
}

func (a *attacher) Tracef(traceLabel string, format string, args ...any) {
	a.Environment.Tracef(traceLabel, a.name+format+" ", args...)
}

func (a *attacher) BaselineSupply() uint64 {
	return a.Branches().Supply(*a.pastCone.GetBaseline())
}

// FinalLedgerCoverage calculates full ledger coverage for the attacher.
// Timestamp is not always defined in the generic attacher, so it is supplied as an argument
// Timestamp is used to determine slot of the attacher and calculate coverage correctly on slot boundaries
func (a *attacher) FinalLedgerCoverage(ts base.LedgerTime, delta ...uint64) uint64 {
	var baselineLC uint64

	// note that timestamp of the transaction can be before the baseline when baseline is snapshot
	if bl := a.pastCone.GetBaseline(); bl != nil && ts.After(bl.Timestamp()) {
		baselineLC = a.Branches().LedgerCoverage(*bl) >> uint64(ts.Slot-bl.Slot())
		if !ts.IsSlotBoundary() {
			baselineLC >>= 1
		}
	}
	var d uint64
	if len(delta) > 0 {
		d = delta[0]
	} else {
		d = a.CoverageDelta()
	}
	return baselineLC + d
}

// RankLedgerCoverage is the full coverage a candidate is ranked by (kb/dag_semantics.md, D8): the
// baseline's absolute coverage, halved per slot to the candidate's slot as in FinalLedgerCoverage, plus the
// coverage delta, halved once per slot the baseline lies further back than the candidate's own slot
// branch. A candidate on a deep baseline, or on a branch that itself sits on one, ranks near zero however
// large its delta. For a normal baseline it equals FinalLedgerCoverage, which stays the value stored and
// declared.
func (a *attacher) RankLedgerCoverage(ts base.LedgerTime, delta ...uint64) uint64 {
	d := a.CoverageDelta()
	if len(delta) > 0 {
		d = delta[0]
	}
	d >>= a.deltaShift(ts)
	bl := a.pastCone.GetBaseline()
	if bl == nil || !ts.After(bl.Timestamp()) {
		return d
	}
	inherited, _ := a.Branches().AbsoluteCoverage(*bl)
	inherited >>= uint64(ts.Slot - bl.Slot())
	if !ts.IsSlotBoundary() {
		inherited >>= 1
	}
	return inherited + d
}

// RankScore is FinalScore for ranking candidates, discounted as RankLedgerCoverage: the delta halved by the
// baseline's age, a branch inheriting its baseline's absolute coverage, any other transaction its
// baseline's score halved once more per slot the baseline itself skipped. FinalScore stays the score stored
// on the vertex.
func (a *attacher) RankScore(ts base.LedgerTime) (uint64, bool) {
	score, _, ok := a.finalScore(ts, a.deltaShift(ts), true)
	return score, ok
}

// deltaShift is how many times D8 halves the coverage delta of a transaction at ts: once per slot
// between its baseline and ts, less the one slot a branch always spans.
func (a *attacher) deltaShift(ts base.LedgerTime) uint64 {
	bl := a.pastCone.GetBaseline()
	if bl == nil || ts.Slot <= bl.Slot() {
		return 0
	}
	n := uint64(ts.Slot - bl.Slot())
	if ts.IsSlotBoundary() {
		n--
	}
	return n
}

// FinalScore is the adjusted coverage (kb/dag_semantics.md, kb/coverage_adjustment.md) of the
// transaction the attacher stands for,
// the sequencers' decision score; FinalLedgerCoverage stays the coverage for every other purpose.
// It mirrors FinalLedgerCoverage with the adjusted delta. A branch inherits the stored classical coverage
// of its previous branch; any other transaction inherits the score of its baseline branch. ok is false
// where an input is missing: a baseline older than the transaction's timestamp allows (a snapshot), a
// baseline branch without a score (not attached by this node, e.g. loaded at start), or a cone whose
// descent cannot be decided. delta is the adjusted coverage delta the score adds.
func (a *attacher) FinalScore(ts base.LedgerTime) (score, delta uint64, ok bool) {
	return a.finalScore(ts, 0, false)
}

func (a *attacher) finalScore(ts base.LedgerTime, deltaShift uint64, rank bool) (score, delta uint64, ok bool) {
	bl := a.pastCone.GetBaseline()
	if bl == nil || !ts.After(bl.Timestamp()) {
		return 0, 0, false
	}
	// the shared part of a branch's delta is measured against the coverage delta its previous branch
	// carries (kb/dag_semantics.md, D9: nothing aggregated over the state)
	var reference *uint64
	if ts.IsSlotBoundary() && ts.Slot >= SharedScoreActivationSlot {
		bd := a.Branches().Get(*bl)
		if bd == nil {
			return 0, 0, false
		}
		reference = &bd.CoverageDelta
	}
	delta, counted, ok := a.pastCone.AdjustedCoverageDeltaRaw(ts, reference)
	if !ok {
		return 0, 0, false
	}
	if reference == nil {
		counted = nil
	}
	delta += a.scoreBonusAdjustment(counted)
	delta >>= deltaShift

	var inherited uint64
	if ts.IsSlotBoundary() {
		if rank {
			inherited, _ = a.Branches().AbsoluteCoverage(*bl)
		} else {
			inherited = a.Branches().LedgerCoverage(*bl)
		}
	} else {
		blScore := AttachTxID(*bl, a).GetScoreP()
		if blScore == nil {
			return 0, 0, false
		}
		inherited = *blScore >> 1
		if rank {
			_, skipped := a.Branches().AbsoluteCoverage(*bl)
			inherited >>= skipped
		}
	}
	return inherited>>uint64(ts.Slot-bl.Slot()) + delta, delta, true
}

// CoverageDelta returns the coverage delta of the past cone.
// Uses the global node context (a.Ctx()) rather than context.Background() so that
// CoverageDeltaRaw — which reads state via BadgerDB — bails out cleanly on node
// shutdown instead of racing with a closed DB and panicking. Any ctx error is
// intentionally swallowed: during shutdown the result is unused (vertex is abandoned).
func (a *attacher) CoverageDelta() (delta uint64) {
	delta, _ = a.pastCone.CoverageDeltaRaw(a.Ctx(), a.getBaselineStateReader)
	delta += a.coverageDeltaAdjustment()
	return
}

func (a *attacher) CoverageDeltaWithContext(ctx context.Context) (delta uint64, err error) {
	delta, err = a.pastCone.CoverageDeltaRaw(ctx, a.getBaselineStateReader)
	if err != nil {
		return
	}
	delta += a.coverageDeltaAdjustment()
	return
}

// SequencerFrozenCoverageDelta returns the signed change in total frozen-by-
// delegation tokens (across all sequencers) over this past cone's delta. See
// PastCone.SequencerFrozenCoverageDelta.
func (a *attacher) SequencerFrozenCoverageDelta() int64 {
	return a.pastCone.SequencerFrozenCoverageDelta()
}

// BaselineFrozenCoverage returns the total frozen-by-delegation tokens recorded
// on the baseline branch — the value onto which this branch's
// SequencerFrozenCoverageDelta is accumulated.
func (a *attacher) BaselineFrozenCoverage() uint64 {
	return a.Branches().FrozenCoverage(*a.pastCone.GetBaseline())
}

// coverageDeltaAdjustment is equal:
// - zero if the sequencer output of the baseline is consumed
// - inflation of the branch, if the output is not consumed
// This makes the minimum value of the coverage delta equal to the inflation (branch bonus inflation) of the baseline branch
func (a *attacher) coverageDeltaAdjustment() uint64 {
	bl := a.pastCone.GetBaseline()
	a.Assertf(bl != nil, "baseline != nil")
	seqOutID, ok := a.Branches().SequencerOutputID(*bl)
	a.Assertf(ok, "can't find sequencer output for baseline %s", bl.StringShort)

	if wOut := AttachOutputID(seqOutID, a); !a.pastCone.IsConsumed(wOut) {
		return wOut.Output().Inflation()
	}
	return 0
}

// SharedScoreActivationSlot is the first slot whose branches count their delta in the score over its
// shared part only (kb/dag_semantics.md, shared part of a branch's delta): content not held by chains
// with most of the active capital adds nothing, so withheld or private content cannot win a branch.
// A constant of the node release, every node switching at the same slot; a variable only so that
// tests and rehearsals can set it.
var SharedScoreActivationSlot uint32 = 372000

// OracleEnforcementSlot is the first slot whose branches are rejected when their stem commits to
// oracle data other than the node computes (kb/oracle_data.md). Before it a mismatch is only logged:
// a node of an earlier release ignores the commitment, so rejecting while both releases run would
// let a sequencer split them with a wrong commitment on purpose. A constant of the node release,
// every node switching at the same slot; a variable only so that tests and rehearsals can set it.
var OracleEnforcementSlot uint32 = 542000

// BonusTermActivationSlot is the slot from which a baseline branch of library upgrade 7 contributes
// the tie-break term to the score instead of its bonus: 0, together with the upgrade, unless set to
// a later slot when the upgrade is listed.
var BonusTermActivationSlot uint32

// scoreBonusAdjustment is the baseline branch's part of the score (the adjusted coverage). Up to
// library upgrade 7 it is coverageDeltaAdjustment, the bonus counted for its issuer. From it, for a
// baseline branch of its slot, it is the tie-break term sigma x u - B, the bonus counted against its
// issuer whether its sequencer output is consumed or not (ledger.TieBreakScoreTerm); classical
// coverage keeps the bonus as the tokens it is. With counted, the bonus is taken back only when the
// sequencer output's weight entered the delta: over the shared part of a branch's delta a consumed
// output counts only when its consumer is shared. From library upgrade 9 the term is the
// baseline's lottery term T instead of sigma x u - B (ledger.LotteryScoreTerm), by the draw alone
// in the upgrade's first two slots.
func (a *attacher) scoreBonusAdjustment(counted func(vertex.WrappedOutput) bool) uint64 {
	bl := a.pastCone.GetBaseline()
	a.Assertf(bl != nil, "baseline != nil")
	lib := ledger.L(bl.Slot())
	if !lib.HasUpgrade7() || bl.Slot() < BonusTermActivationSlot {
		return a.coverageDeltaAdjustment()
	}
	if lib.HasUpgrade9() {
		if !lib.LotteryStarted(bl.Slot()) {
			// the first two slots of the upgrade: the draw alone
			draw, _, found := a.Branches().TieBreakData(*bl)
			a.Assertf(found, "can't find branch data for baseline %s", bl.StringShort)
			return ledger.DrawScoreTerm(lib.TieBreakSigma, draw, a.baselineSeqOutputCounted(counted))
		}
		rank, found := a.Branches().LotteryRank(*bl)
		a.Assertf(found, "can't find branch data for baseline %s", bl.StringShort)
		return ledger.LotteryScoreTerm(rank.T, a.baselineSeqOutputCounted(counted))
	}
	draw, bonus, found := a.Branches().TieBreakData(*bl)
	a.Assertf(found, "can't find branch data for baseline %s", bl.StringShort)
	return ledger.TieBreakScoreTerm(lib.TieBreakSigma, draw, bonus, a.baselineSeqOutputCounted(counted))
}

// baselineSeqOutputCounted tells whether the baseline branch's sequencer output is counted in the
// delta: consumed in the past cone, and over the shared part of a branch's delta only when its
// consumer is shared.
func (a *attacher) baselineSeqOutputCounted(counted func(vertex.WrappedOutput) bool) bool {
	seqOutID, _ := a.Branches().SequencerOutputID(*a.pastCone.GetBaseline())
	wOut := AttachOutputID(seqOutID, a)
	if counted != nil {
		return counted(wOut)
	}
	return a.pastCone.IsConsumed(wOut)
}

func (a *attacher) CheckConflicts(ctx context.Context) (*vertex.WrappedOutput, error) {
	return a.pastCone.CheckConflicts(ctx, a.getBaselineStateReader)
}

// SlotInflation sums all inflation amounts in the past cone structure.
// For the incremental attacher inflation at the tip is not included
func (a *attacher) SlotInflation() uint64 {
	return a.pastCone.SlotInflation()
}

// NumNewTransactionsInPastCone returns the count of new (non-rooted)
// transactions in the past cone — i.e. txs that this branch is committing
// for the first time. For the incremental attacher the tip is not included.
func (a *attacher) NumNewTransactionsInPastCone() int {
	return a.pastCone.NumNewTransactions()
}

// DAGDeltaValuesInPastCone returns, in one pass over the delta, the values the branch stem carries
// about it: the counts of DAGDeltaData and the oracle data. For the incremental attacher the tip is not
// included; the branch builder passes its own sequencer ID via includeSeq so the predicted numSeq
// matches the verifier. ok is false when a sequencer transaction of the delta has no body.
func (a *attacher) DAGDeltaValuesInPastCone(includeSeq ...base.ChainID) (vertex.DAGDeltaValues, bool) {
	return a.pastCone.DAGDeltaValues(includeSeq...)
}

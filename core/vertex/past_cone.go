package vertex

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"weak"

	"github.com/lunfardo314/proxima/core/core_modules/branches"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/lines"
	"github.com/lunfardo314/proxima/util/set"
	"github.com/lunfardo314/proxima/util/set256"
	"golang.org/x/exp/maps"
)

// Attacher keeps list of past cone vertices.
// The vertices of consideration are all vertices in the past cone back to the 'rooted' ones
// 'rooted' are the ones which belong to the baseline state.
// each vertex in the attacher has local flags, which defines its status in the scope of the attacher
// The goal of the attacher is to make all vertices marked as 'defined', i.e. either 'rooted' or with its past cone checked
// and valid
// Flags (except 'asked for poke') become final and immutable after they are set 'ON'

type (
	FlagsPastCone byte

	PastCone struct {
		global.Logging // TODO not very necessary
		tip            *WrappedTx
		txTs           base.LedgerTime
		name           string

		// Live branch index, used by the stale-S- safety net in _checkVertex to
		// cross-check a consumer flag against the committed state of the baseline.
		// Set via SetBranches; nil only in test scaffolding, which disables the net.
		branches *branches.Branches

		*PastConeBase
		delta *PastConeBase
	}

	PastConeBase struct {
		baselineBranchID  *base.TransactionID
		vertices          map[*WrappedTx]FlagsPastCone // byte is used by attacher for flags
		virtuallyConsumed map[*WrappedTx]set.Set[byte]
		attachmentCost    int
	}
)

const (
	FlagPastConeVertexKnown             = FlagsPastCone(0b00000001) // each vertex of consideration has this flag on
	FlagPastConeVertexDefined           = FlagsPastCone(0b00000010) // means vertex is 'defined', i.e. its validity is checked
	FlagPastConeVertexCheckedInTheState = FlagsPastCone(0b00000100) // means vertex has been checked if it is in the state (it may or may not be there)
	FlagPastConeVertexInTheState        = FlagsPastCone(0b00001000) // means vertex is definitely in the state (must be checked before)
	FlagPastConeVertexAskedForPoke      = FlagsPastCone(0b01000000) //
	FlagPastConeDirectCost              = FlagsPastCone(0b10000000) // vertex contributes to direct attachment cost (not merged from other past cones)
)

func (f FlagsPastCone) FlagsUp(fl FlagsPastCone) bool {
	return f&fl == fl
}

func (f FlagsPastCone) String() string {
	return fmt.Sprintf("%08b known: %v, defined: %v, inTheState: (%v,%v), poke: %v, directCost: %v",
		f,
		f.FlagsUp(FlagPastConeVertexKnown),
		f.FlagsUp(FlagPastConeVertexDefined),
		f.FlagsUp(FlagPastConeVertexCheckedInTheState),
		f.FlagsUp(FlagPastConeVertexInTheState),
		f.FlagsUp(FlagPastConeVertexAskedForPoke),
		f.FlagsUp(FlagPastConeDirectCost),
	)
}

// we are using sync.Pool for heap optimization

func NewPastConeBase(baselineID *base.TransactionID) *PastConeBase {
	ret := &PastConeBase{
		vertices:         make(map[*WrappedTx]FlagsPastCone),
		baselineBranchID: baselineID,
	}
	return ret
}

func NewPastCone(env global.Logging, tip *WrappedTx, txTs base.LedgerTime, name string) *PastCone {
	return newPastConeFromBase(env, tip, txTs, name, NewPastConeBase(nil))
}

func newPastConeFromBase(env global.Logging, tip *WrappedTx, targetTs base.LedgerTime, name string, pb *PastConeBase) *PastCone {
	return &PastCone{
		Logging:      env,
		tip:          tip,
		txTs:         targetTs,
		name:         name,
		PastConeBase: pb,
	}
}

func (pb *PastConeBase) CloneImmutable() *PastConeBase {
	util.Assertf(len(pb.virtuallyConsumed) == 0, "len(pb.virtuallyConsumed)==0")

	ret := &PastConeBase{
		baselineBranchID: pb.baselineBranchID,
		vertices:         make(map[*WrappedTx]FlagsPastCone, len(pb.vertices)),
	}
	for vid, flags := range pb.vertices {
		ret.vertices[vid] = flags
	}
	return ret
}

// Clone creates a deep copy of PastConeBase including virtuallyConsumed state.
func (pb *PastConeBase) Clone() *PastConeBase {
	ret := &PastConeBase{
		baselineBranchID: pb.baselineBranchID,
		vertices:         make(map[*WrappedTx]FlagsPastCone, len(pb.vertices)),
		attachmentCost:   pb.attachmentCost,
	}
	for vid, flags := range pb.vertices {
		ret.vertices[vid] = flags
	}
	if len(pb.virtuallyConsumed) > 0 {
		ret.virtuallyConsumed = make(map[*WrappedTx]set.Set[byte], len(pb.virtuallyConsumed))
		for vid, indices := range pb.virtuallyConsumed {
			ret.virtuallyConsumed[vid] = indices.Clone()
		}
	}
	return ret
}

func (pb *PastConeBase) addVirtuallyConsumedOutput(wOut WrappedOutput) {
	if pb.virtuallyConsumed == nil {
		pb.virtuallyConsumed = map[*WrappedTx]set.Set[byte]{}
	}
	if consumedIndices := pb.virtuallyConsumed[wOut.VID]; len(consumedIndices) == 0 {
		pb.virtuallyConsumed[wOut.VID] = set.New[byte](wOut.Index)
	} else {
		consumedIndices.Insert(wOut.Index)
	}
}

func (pb *PastConeBase) Lines(prefix ...string) *lines.Lines {
	ret := lines.New(prefix...)
	if pb == nil {
		ret.Add("<nil pastCone>")
		return ret
	}
	ret.Add("baseline: %s", pb.baselineBranchID.String())
	for vid := range pb.vertices {
		ret.Add("  dept %s", vid.IDShortString())
	}
	for vid := range pb.virtuallyConsumed {
		ret.Add("  virt %s", vid.IDShortString())
	}
	return ret
}

func (pb *PastConeBase) Dispose() {
	if pb == nil {
		return
	}
	pb.baselineBranchID = nil
	clear(pb.vertices)
	pb.vertices = nil
	clear(pb.virtuallyConsumed)
	pb.virtuallyConsumed = nil
}

func (pb *PastConeBase) _isVirtuallyConsumed(wOut WrappedOutput) bool {
	if len(pb.virtuallyConsumed) == 0 {
		return false
	}
	if consumedIndices := pb.virtuallyConsumed[wOut.VID]; len(consumedIndices) > 0 {
		return consumedIndices.Contains(wOut.Index)
	}
	return false
}

func (pb *PastConeBase) Len() int {
	return len(pb.vertices)
}

// VertexSet returns the set of all vertices in the past cone.
// Used to track which vertices are confirmed in a branch for fine-grained pruning.
func (pb *PastConeBase) VertexSet() set.Set[*WrappedTx] {
	return set.NewFromKeys(pb.vertices)
}

// ContainsBootstrapTransaction reports whether the past cone contains a bootstrap transaction
// of the given slot, i.e. whether the transaction being built descends from one.
// The scan is exact: past cone vertices of the target slot are Good sequencer transactions —
// never rooted (the baseline branch is always in an earlier slot) and never virtual — so the
// transaction body IsBootstrapMode reads is always there.
func (pb *PastConeBase) ContainsBootstrapTransaction(slot uint32) bool {
	for vid := range pb.vertices {
		if vid.Slot() != slot {
			continue
		}
		util.Assertf(!vid.IsVirtualTx(), "ContainsBootstrapTransaction: %s of the target slot is a virtual tx", vid.IDShortString)
		if vid.IsBootstrapMode() {
			return true
		}
	}
	return false
}

// HoldsSubstitutedBaseline reports whether a sequencer vertex not in the baseline state, in the
// pending delta if one is open and otherwise in the whole past cone, was attached against the
// retained-history floor substituted for its own, older baseline: such a vertex was not fully checked
// on this node. A floor substituted by the restart rebuild, a branch above the retained-history floor,
// does not count.
func (pc *PastCone) HoldsSubstitutedBaseline() bool {
	pb := pc.PastConeBase
	if pc.delta != nil {
		pb = pc.delta
	}
	for vid, flags := range pb.vertices {
		if !vid.IsSequencerTransaction() || flags.FlagsUp(FlagPastConeVertexInTheState) || !vid.BaselineSubstituted() {
			continue
		}
		if baseline, ok := vid.BaselineBranch(); ok && (pc.branches == nil || baseline.Slot() <= pc.branches.EarliestSlot()) {
			return true
		}
	}
	return false
}

// References reports whether vid is present in the past cone — a direct map lookup, cheaper
// than building a VertexSet. Safe to call lock-free only on a Good (immutable) past cone.
func (pb *PastConeBase) References(vid *WrappedTx) bool {
	_, ok := pb.vertices[vid]
	return ok
}

// CommittedVertexSet returns only the not-rooted (newly-committed) vertices of the past
// cone — the delta this branch adds to the state — excluding the inherited rooted boundary.
// These match Mutations()' committedTxs (the not-in-state branch of that iteration).
//
// Used for branchVertices pruning (RegisterBranchVertices) so each vertex is tracked under
// the branch that first commits it and is pruned when that branch ages out. Registering the
// full VertexSet instead re-registered the inherited rooted boundary under every successor
// branch, so old vertices were perpetually refreshed into recent branches, never became
// branchPruneDepth-deep, and were never reclaimed — the unbounded memDAG leak (oldestSlot
// frozen at the restart slot). The inherited boundary is pruned by wall-clock TTL instead.
func (pb *PastConeBase) CommittedVertexSet() set.Set[*WrappedTx] {
	ret := set.New[*WrappedTx]()
	for vid, flags := range pb.vertices {
		if !flags.FlagsUp(FlagPastConeVertexInTheState) {
			ret.Insert(vid)
		}
	}
	return ret
}

// AttachmentCost is sum of attachment costs of all non-sequencer vertices that ar definitely not in the state
func (pc *PastCone) AttachmentCost() (ret int) {
	if pc.delta == nil {
		return pc.attachmentCost
	}
	return pc.attachmentCost + pc.delta.attachmentCost
}

func (pc *PastCone) addToAttachmentCost(delta int) {
	if pc.delta != nil {
		pc.delta.attachmentCost += delta
	} else {
		pc.attachmentCost += delta
	}
}

// AttachmentCostDirect calculates attachment cost by iterating vertices with FlagPastConeDirectCost.
// Only vertices that were directly added (not merged from other past cones) contribute to the cost.
func (pc *PastCone) AttachmentCostDirect() (ret int) {
	pc.forAllVertices(func(vid *WrappedTx) bool {
		if pc.Flags(vid).FlagsUp(FlagPastConeDirectCost) {
			ret += vid.AttachmentCost()
		}
		return true
	})
	return
}

func (pc *PastCone) AddVirtuallyConsumedOutput(ctx context.Context, wOut WrappedOutput, getStateReader func(branchID base.TransactionID) multistate.StateReader) (*WrappedOutput, error) {
	if pc.delta == nil {
		pc.addVirtuallyConsumedOutput(wOut)
		return pc.CheckConflicts(ctx, getStateReader)
	}
	if pc.isVirtuallyConsumed(wOut) {
		return nil, nil
	}
	pc.delta.addVirtuallyConsumedOutput(wOut)
	return pc.CheckConflicts(ctx, getStateReader)
}

func (pc *PastCone) isVirtuallyConsumed(wOut WrappedOutput) bool {
	if pc.PastConeBase._isVirtuallyConsumed(wOut) {
		return true
	}
	if pc.delta != nil {
		return pc.delta._isVirtuallyConsumed(wOut)
	}
	return false
}

// SetBranches wires the live Branches index into this past cone, enabling the
// stale-S- safety net in _checkVertex. Safe to pass nil. Called once by the
// attacher at construction.
func (pc *PastCone) SetBranches(br *branches.Branches) {
	pc.branches = br
}

// baselineKnowsTx delegates to the live Branches index to answer "is txid in the
// committed state of pc.baselineBranchID?". Returns false if the past cone was
// constructed without a Branches reference (primarily test scaffolding) or has no
// baseline set.
func (pc *PastCone) baselineKnowsTx(txid base.TransactionID) bool {
	if pc.branches == nil || pc.baselineBranchID == nil {
		return false
	}
	return pc.branches.BranchKnowsTransaction(*pc.baselineBranchID, txid)
}

func (pc *PastCone) Assertf(cond bool, format string, args ...any) {
	if cond {
		return
	}
	pcStr := pc.LinesShort("      ").Join("\n")
	argsExt := append(slices.Clone(args), pcStr)
	pc.Logging.Assertf(cond, format+"\n---- past cone ----\n%s", argsExt...)
}

// ErrBaselineStateNotAvailable is returned by the past-cone checks when the resolved baseline's state
// is missing on this node. It is reached when the baseline is a losing branch that was never committed
// and has left the branch cache (branchDataCacheTTLSlots) before a milestone resolving to it finished —
// e.g. such a milestone revived after the branch expired. The state is missing on this node only, so
// the transaction gets no verdict: the attacher drops it (re-attachable later) and the node keeps
// running, since other nodes holding the branch's state may still accept it.
var ErrBaselineStateNotAvailable = errors.New("baseline state is not available")

// baselineStateNotAvailable builds and returns ErrBaselineStateNotAvailable. It does NOT stop the node
// and does NOT log: the condition is local and recoverable and can recur during catch-up, so logging the
// whole past cone on every occurrence would be noise. The milestone attacher records it with one tx-log
// line and a counter instead (see ErrBaselineStateNotAvailable).
func (pc *PastCone) baselineStateNotAvailable() error {
	return fmt.Errorf("%w: baseline %s, past cone %s", ErrBaselineStateNotAvailable, pc.GetBaseline().StringShort(), pc.name)
}

func (pc *PastCone) SetBaseline(baselineID *base.TransactionID) {
	pc.Assertf(baselineID.IsBranchTransaction(), "branch tx expected in past cone %s, got %s", pc.name, baselineID.StringShort)

	if pc.delta == nil {
		pc.baselineBranchID = baselineID
	} else {
		pc.delta.baselineBranchID = baselineID
	}
}

func (pc *PastCone) GetBaseline() *base.TransactionID {
	if pc.baselineBranchID != nil {
		return pc.baselineBranchID
	}
	if pc.delta != nil {
		return pc.delta.baselineBranchID
	}
	return nil
}

// Clone creates an independent deep copy of the PastCone.
// Must be called with no pending delta (asserted).
// Vertex pointers (WrappedTx) are shared — only the mutable tracking state is copied.
func (pc *PastCone) Clone(name string) *PastCone {
	util.Assertf(pc.delta == nil, "PastCone.Clone: no pending delta allowed")

	return &PastCone{
		Logging:      pc.Logging,
		tip:          pc.tip,
		txTs:         pc.txTs,
		name:         name,
		PastConeBase: pc.PastConeBase.Clone(),
	}
}

func (pc *PastCone) BeginDelta() {
	util.Assertf(pc.delta == nil, "BeginDelta: pc.delta == nil")
	pc.delta = NewPastConeBase(pc.baselineBranchID)
}

func (pc *PastCone) CommitDelta() {
	util.Assertf(pc.delta != nil, "CommitDelta: pc.delta != nil")

	pc.baselineBranchID = pc.delta.baselineBranchID
	for vid, flags := range pc.delta.vertices {
		pc.vertices[vid] = flags
	}
	for vid, consumedIndices := range pc.delta.virtuallyConsumed {
		for idx := range consumedIndices {
			pc.addVirtuallyConsumedOutput(WrappedOutput{VID: vid, Index: idx})
		}
	}
	pc.attachmentCost += pc.delta.attachmentCost
	pc.delta = nil
}

func (pc *PastCone) RollbackDelta() {
	if pc.delta == nil {
		return
	}
	pc.delta = nil
}

func (pc *PastCone) Flags(vid *WrappedTx) FlagsPastCone {
	if pc.delta == nil {
		return pc.vertices[vid]
	}
	if f, ok := pc.delta.vertices[vid]; ok {
		return f
	}
	return pc.vertices[vid]
}

func (pc *PastCone) SetFlagsUp(vid *WrappedTx, f FlagsPastCone) {
	if pc.delta == nil {
		pc.vertices[vid] = pc.Flags(vid) | f
	} else {
		pc.delta.vertices[vid] = pc.Flags(vid) | f
	}
}

func (pc *PastCone) SetFlagsDown(vid *WrappedTx, f FlagsPastCone) {
	if pc.delta == nil {
		pc.vertices[vid] = pc.Flags(vid) & ^f
	} else {
		pc.delta.vertices[vid] = pc.Flags(vid) & ^f
	}
}

func (pc *PastCone) IsKnown(vid *WrappedTx) bool {
	return pc.Flags(vid).FlagsUp(FlagPastConeVertexKnown)
}

func (pc *PastCone) IsKnownDefined(vid *WrappedTx) bool {
	return pc.Flags(vid).FlagsUp(FlagPastConeVertexKnown | FlagPastConeVertexDefined)
}

func (pc *PastCone) isVertexInTheState(vid *WrappedTx) (inTheState bool) {
	if inTheState = pc.Flags(vid).FlagsUp(FlagPastConeVertexInTheState); inTheState {
		pc.Assertf(pc.Flags(vid).FlagsUp(FlagPastConeVertexCheckedInTheState), "pc.Flags(vid).FlagsUp(FlagPastConeVertexCheckedInTheState)")
	}
	return
}

// isNotInTheState is definitely known it is not in the state
func (pc *PastCone) isNotInTheState(vid *WrappedTx) bool {
	return pc.IsKnown(vid) &&
		pc.Flags(vid).FlagsUp(FlagPastConeVertexCheckedInTheState) &&
		!pc.Flags(vid).FlagsUp(FlagPastConeVertexInTheState)
}

// IsInTheState is definitely known it is in the state
func (pc *PastCone) IsInTheState(vid *WrappedTx) (rooted bool) {
	return pc.IsKnown(vid) && pc.isVertexInTheState(vid)
}

func (pc *PastCone) MarkVertexKnown(vid *WrappedTx) {
	pc.SetFlagsUp(vid, FlagPastConeVertexKnown)
}

func (pc *PastCone) markVertexWithFlags(vid *WrappedTx, flags FlagsPastCone) {
	pc.SetFlagsUp(vid, flags)
}

// MarkVertexNotInTheState marks the vertex as checked and not in the baseline state.
// The result is provisional: it may be upgraded to in-the-state later if a re-check
// against a newer baseline finds the tx (see UpgradeToInTheState).
// Cost tracking is idempotent — guarded by FlagPastConeDirectCost to prevent double-counting.
func (pc *PastCone) MarkVertexNotInTheState(vid *WrappedTx) {
	pc.Assertf(!pc.IsInTheState(vid), "!pc.IsInTheState(vid)")
	pc.SetFlagsUp(vid, FlagPastConeVertexKnown|FlagPastConeVertexCheckedInTheState)
	if !vid.IsSequencerTransaction() && !pc.Flags(vid).FlagsUp(FlagPastConeDirectCost) {
		pc.addToAttachmentCost(vid.AttachmentCost())
		pc.SetFlagsUp(vid, FlagPastConeDirectCost)
	}
}

// UpgradeToInTheState upgrades a vertex to in-the-state. This happens when a
// PastConeBase merge or the _checkVertex safety net finds that the vertex is in
// fact in the current baseline's state, overriding an earlier (or default) view.
// Reverses the attachment cost added by MarkVertexNotInTheState, if any.
//
// Sets CheckedInTheState alongside InTheState — the invariant isVertexInTheState
// asserts is "InTheState ⇒ CheckedInTheState". Callers that use this on a vertex
// that does not already carry CheckedInTheState (e.g. a baseline branch added
// synthetically via _filterConsumingVertices) would otherwise trip that assert
// on the next read.
func (pc *PastCone) UpgradeToInTheState(vid *WrappedTx) {
	pc.SetFlagsUp(vid, FlagPastConeVertexCheckedInTheState|FlagPastConeVertexInTheState|FlagPastConeVertexDefined)
	if pc.Flags(vid).FlagsUp(FlagPastConeDirectCost) {
		pc.addToAttachmentCost(-vid.AttachmentCost())
		pc.SetFlagsDown(vid, FlagPastConeDirectCost)
	}
}

func (pc *PastCone) ContainsUndefined() bool {
	util.Assertf(pc.delta == nil, "pc.delta==nil")
	util.Assertf(pc.baselineBranchID != nil, "pc.baselineBranchID != nil")
	for vid, flags := range pc.vertices {
		if vid == pc.tip {
			continue
		}
		if *pc.baselineBranchID == vid.ID() {
			continue
		}
		if !flags.FlagsUp(FlagPastConeVertexDefined) {
			return true
		}
	}
	return false
}

// forAllVertices traverses all vertices, both committed and uncommitted
func (pc *PastCone) forAllVertices(fun func(vid *WrappedTx) bool, sortAsc ...bool) {
	all := set.New[*WrappedTx]()
	for vid := range pc.vertices {
		all.Insert(vid)
	}
	if pc.delta != nil {
		for vid := range pc.delta.vertices {
			all.Insert(vid)
		}
	}
	if len(sortAsc) == 0 {
		// no sorting
		for vid := range all {
			if !fun(vid) {
				return
			}
		}
		return
	}
	// requires sorting
	allSlice := maps.Keys(all)
	sort.Slice(allSlice, func(i, j int) bool {
		if !sortAsc[0] {
			i, j = j, i
		}
		return allSlice[i].Before(allSlice[j])
	})
	for _, vid := range allSlice {
		if !fun(vid) {
			return
		}
	}
}

func (pc *PastCone) Lines(prefix ...string) *lines.Lines {
	ret := lines.New(prefix...)
	ret.Add("------ past cone: '%s'", pc.name).
		Add("------ baseline: %s", pc.baselineBranchID.StringShort()).
		Add("------ tip: %s", pc.tip.IDShortString())

	counter := 0
	pc.forAllVertices(func(vid *WrappedTx) bool {
		ret.Add("#%d %s", counter, pc.VertexLine(vid))
		counter++
		return true
	}, true)

	if len(pc.virtuallyConsumed) > 0 {
		ret.Add("----- virtually consumed ----")
		for vid, consumedIndices := range pc.virtuallyConsumed {
			ret.Add("   %s: %+v", vid.IDShortString(), maps.Keys(consumedIndices))
		}
	}
	return ret
}

func (pc *PastCone) VertexLine(vid *WrappedTx) string {
	stateStr := "?"
	if pc.IsInTheState(vid) {
		stateStr = "+"
	} else {
		if pc.isNotInTheState(vid) {
			stateStr = "-"
		}
	}

	lnOut := lines.New()
	for idx, consumers := range pc.consumersByOutputIndex(vid) {
		lnCons := lines.New()
		for _, consumer := range consumers {
			if consumer != nil {
				lnCons.Add("%s", consumer.IDShortString())
			} else {
				lnCons.Add("<nil>")
			}
		}
		lnOut.Add("%d: {%s}", idx, lnCons.Join(", "))
	}
	return fmt.Sprintf("S%s %s consumers: {%s} flags: %s", stateStr, vid.IDShortString(), lnOut.Join(", "), pc.Flags(vid).String())
}

func (pc *PastCone) LinesShort(prefix ...string) *lines.Lines {
	ret := lines.New(prefix...)
	ret.Add("------ past cone: '%s'", pc.name).
		Add("------ baseline: %s", pc.baselineBranchID.StringShort())
	counter := 0
	pc.forAllVertices(func(vid *WrappedTx) bool {
		ret.Add("#%d %s : %s", counter, vid.IDShortString(), pc.vertices[vid].String())
		counter++
		return true
	}, true)
	if len(pc.virtuallyConsumed) > 0 {
		ret.Add("----- virtually consumed ----")
		for vid, consumedIndices := range pc.virtuallyConsumed {
			ret.Add("   %s: %+v", vid.IDShortString(), maps.Keys(consumedIndices))
		}
	}
	return ret
}

// ConsumersOf returns the transactions in the past cone consuming the output; nil stands for
// a consumption by the baseline state
func (pc *PastCone) ConsumersOf(wOut WrappedOutput) []*WrappedTx {
	return pc.findConsumersOf(wOut)
}

func (pc *PastCone) findConsumersOf(wOut WrappedOutput) []*WrappedTx {
	wOut.VID.mutexDescendants.RLock()
	defer wOut.VID.mutexDescendants.RUnlock()

	return pc.findConsumersNoLock(wOut)
}

func (pc *PastCone) findConsumersNoLock(wOut WrappedOutput) []*WrappedTx {
	ret := make([]*WrappedTx, 0)
	if virtuallyConsumed := pc.isVirtuallyConsumed(wOut); virtuallyConsumed {
		ret = append(ret, nil)
	}
	return append(ret, pc._filterConsumingVertices(wOut.VID.consumed[wOut.Index])...)
}

// _filterConsumingVertices returns the consumers in the past cone. The cone holds its members strongly,
// so none of them can be missing from the weakly held consumer set.
func (pc *PastCone) _filterConsumingVertices(consumers set.Set[weak.Pointer[WrappedTx]]) []*WrappedTx {
	ret := make([]*WrappedTx, 0, 2)
	for w := range consumers {
		vid := w.Value()
		if vid == nil {
			continue
		}
		if pc.IsKnown(vid) {
			ret = append(ret, vid)
			continue
		}
		// The baseline branch is not in pc.vertices but IS a legitimate consumer
		// of outputs in the past cone (e.g. it consumes the predecessor's stem).
		// Without this, CheckAndClean removes in-state branches whose stem consumer
		// (the baseline) is invisible, stripping conflict evidence from the PastConeBase.
		if pc.baselineBranchID != nil && vid.ID() == *pc.baselineBranchID {
			ret = append(ret, vid)
		}
	}
	if len(ret) == 0 {
		return nil
	}
	return ret
}

func (pb *PastConeBase) _virtuallyConsumedIndexSet(vid *WrappedTx) set.Set[byte] {
	if len(pb.virtuallyConsumed) == 0 {
		return set.New[byte]()
	}
	ret := pb.virtuallyConsumed[vid]
	if len(ret) == 0 {
		return set.New[byte]()
	}
	return ret.Clone()
}

func (pc *PastCone) consumersByOutputIndex(vid *WrappedTx) map[byte][]*WrappedTx {
	ret := make(map[byte][]*WrappedTx)

	virtuallyConsumedIndices := pc._virtuallyConsumedIndexSet(vid)
	if pc.delta != nil {
		virtuallyConsumedIndices.AddAll(pc.delta._virtuallyConsumedIndexSet(vid))
	}

	vid.mutexDescendants.RLock()
	defer vid.mutexDescendants.RUnlock()

	for idx, allConsumers := range vid.consumed {
		consumers := pc._filterConsumingVertices(allConsumers)
		if len(consumers) > 0 {
			ret[idx] = consumers
		}
	}

	for idx := range virtuallyConsumedIndices {
		lst := ret[idx]
		if len(lst) > 0 {
			lst = append(lst, nil)
		} else {
			lst = []*WrappedTx{nil}
		}
		ret[idx] = lst
	}

	if len(ret) > 0 {
		return ret
	}
	return nil
}

func (pc *PastCone) consumedUTXOIndices(vid *WrappedTx) []byte {
	return maps.Keys(pc.consumersByOutputIndex(vid))
}

// mustNotConsumedIndices returns indices of the transaction which are definitely not consumed
// panics in case of conflicting past cone
func (pc *PastCone) producedIndices(vid *WrappedTx) []byte {
	numProduced := vid.NumProducedOutputs()
	pc.Assertf(numProduced > 0, "numProduced>0")

	if pc.IsInTheState(vid) {
		return nil
	}
	byIdx := pc.consumersByOutputIndex(vid)

	ret := make([]byte, 0, numProduced-len(byIdx))
	for i := 0; i < numProduced; i++ {
		if _, found := byIdx[byte(i)]; !found {
			ret = append(ret, byte(i))
		}
	}
	if len(ret) > 0 {
		return ret
	}
	return nil
}

type MutationStats struct {
	NumConfirmedTransactions int
	NumDeleted               int
	NumCreated               int
	// AmountDeleted/AmountCreated are the token-balance sums of the DEL/ADD output
	// mutations — the same delAmount/addAmount updateTrie checks at commit. Summed here
	// while the outputs are already in hand so the branch aggregate conservation invariant
	// (created == deleted + slotInflation) can be enforced at wrap-up, before the deferred
	// commit, instead of only detonating there.
	AmountDeleted uint64
	AmountCreated uint64
}

func (pc *PastCone) Mutations() (muts *multistate.Mutations, stats MutationStats, txs []base.TransactionID) {
	muts = multistate.NewMutations()
	txs = make([]base.TransactionID, 0)

	// need to handle discontinued chains
	deletedChainIDs := set.New[base.ChainID]()
	producedChainIDs := set.New[base.ChainID]()

	// generate ADD TX and ADD OUTPUT mutations
	for vid := range pc.vertices {
		if pc.IsInTheState(vid) {
			// generate DEL mutations
			for idx, consumersOfRooted := range pc.consumersByOutputIndex(vid) {
				pc.Assertf(len(consumersOfRooted) == 1, "Mutations: len(consumersOfRooted)==1")

				// A nil consumer is a virtual consumption: the sequencer's IncrementalAttacher
				// reserved this rooted output for its milestone-in-construction (see
				// addVirtuallyConsumedOutput). That reservation is by definition a delta consumer
				// not in the state, so the rooted output leaves the UTXO set and MUST emit a DEL —
				// the mirror of producedIndices() excluding a virtually-consumed output from the ADD
				// set. Omitting it left `deleted` short by the output's amount and tripped the
				// wrap-up conservation guard (created != deleted + slotInflation).
				if consumersOfRooted[0] == nil || pc.isNotInTheState(consumersOfRooted[0]) {
					oid := vid.OutputID(idx)
					o := vid.MustOutputAt(idx)
					if cc := o.ChainConstraint(); cc != nil {
						chainID := cc.ChainID
						if cc.IsOrigin() {
							chainID = base.MakeOriginChainID(oid)
						}
						// chain output deleted
						deletedChainIDs.Insert(chainID)
					}
					muts.InsertDelOutputMutation(oid)
					stats.NumDeleted++
					stats.AmountDeleted += o.TokenBalance()
				}
			}
		} else {
			// DEBUG: detect orphaned branch in mutations (skip tip)
			if vid.IsBranchTransaction() && vid != pc.tip {
				util.Assertf(pc.baselineBranchID != nil && vid.ID() == *pc.baselineBranchID,
					"ORPHANED BRANCH %s in past cone %s (baseline %s, tip %s)",
					vid.IDShortString, pc.name, pc.baselineBranchID.StringShort, pc.tip.IDShortString)
			}
			produced := pc.producedIndices(vid)
			var unspent set256.Set256
			unspent.InsertAll(produced...)
			muts.InsertAddTxMutation(vid.id, unspent)
			stats.NumConfirmedTransactions++
			txs = append(txs, vid.id)

			// ADD OUTPUT mutations only for not consumed outputs
			for _, idx := range produced {
				o := vid.MustOutputAt(idx)
				oid := vid.OutputID(idx)
				muts.InsertAddOutputMutation(oid, o)
				stats.NumCreated++
				stats.AmountCreated += o.TokenBalance()

				if cc := o.ChainConstraint(); cc != nil {
					chainID := cc.ChainID
					if cc.IsOrigin() {
						chainID = base.MakeOriginChainID(oid)
					}
					producedChainIDs.Insert(chainID)
				}
			}
		}
	}
	// add delchain mutations for those chain IDs which were deleted and wasn't produced
	for chainID := range producedChainIDs {
		deletedChainIDs.Remove(chainID)
	}
	for chainID := range deletedChainIDs {
		muts.InsertDelChainMutation(chainID)
	}
	return
}

func (pc *PastCone) hasRooted() bool {
	for vid, flags := range pc.vertices {
		if flags.FlagsUp(FlagPastConeVertexInTheState) {
			return true
		}
		// baseline defines the state — it is implicitly rooted even when not marked InTheState
		// (detached branches have defined=false, so defineInTheStateStatus is never called for them)
		if pc.baselineBranchID != nil && vid.ID() == *pc.baselineBranchID {
			return true
		}
	}
	return false
}

func (pc *PastCone) IsComplete() bool {
	switch {
	case pc.delta != nil:
		return false
	case pc.ContainsUndefined():
		return false
	case !pc.hasRooted():
		return false
	}
	return true
}

// reconcilableUnder reports whether pcb — anchored to a branch on a lineage incompatible with the merge
// target's current baseline — can still be merged under that baseline. It can iff every delta vertex of pcb
// (all but pcb's own foreign baseline branch) is already committed in the current baseline's state, per the
// knowsInCurrentBaseline oracle. Then pcb contributes only pre-fork, lineage-neutral history and the foreign
// baseline label is irrelevant; otherwise pcb carries genuinely foreign content and the merge is a conflict.
func (pcb *PastConeBase) reconcilableUnder(knowsInCurrentBaseline func(txid base.TransactionID) bool) bool {
	for vid := range pcb.vertices {
		if vid.ID() == *pcb.baselineBranchID {
			continue
		}
		if !knowsInCurrentBaseline(vid.id) {
			return false
		}
	}
	return true
}

// MergePastCone checks the compatibility of baselines and swaps them if necessary.
// Does not check for double-spends
func (pc *PastCone) MergePastCone(pcb *PastConeBase, br *branches.Branches) bool {
	if len(pcb.vertices) == 0 {
		return true
	}
	currentBaseline := pc.GetBaseline()
	pc.Assertf(currentBaseline != nil && pcb.baselineBranchID != nil, "pc.GetBaseline() != nil && pcb.baselineBranchID != nil")

	compatible, needsBaselineSwap := br.IsDescendantBranch(*pcb.baselineBranchID, *currentBaseline)
	if !compatible {
		// pcb is anchored to a branch on a DIFFERENT lineage than the current baseline. This is the
		// multi-branch-per-slot cross-pin an out-of-sync node hits when it forward-syncs through steady-state
		// traffic (several sequencer branches per slot): a Good sequencer vertex can carry a PastConeBase whose
		// baseline was floor-labeled to one lineage while a merging attacher sits on another. Reconcile instead
		// of wedging the LRB when every delta vertex of pcb is already committed in the current baseline's
		// state — then pcb adds only pre-fork, lineage-neutral history that merges soundly under the current
		// baseline (the foreign baseline frontier is dropped, the current baseline replaces it). If any vertex
		// is genuinely foreign-lineage content the current baseline does not know, it is a real conflict.
		if !pcb.reconcilableUnder(func(txid base.TransactionID) bool {
			return br.BranchKnowsTransaction(*currentBaseline, txid)
		}) {
			return false
		}
		for vid := range pcb.vertices {
			if vid.ID() == *pcb.baselineBranchID {
				continue
			}
			pc.SetFlagsUp(vid, FlagPastConeVertexKnown|FlagPastConeVertexCheckedInTheState|FlagPastConeVertexInTheState|FlagPastConeVertexDefined)
		}
		return true
	}
	if needsBaselineSwap {
		pc.SetBaseline(pcb.baselineBranchID)
		old := *currentBaseline
		// must set the old baseline is in checked and in the state and defined
		pc.forAllVertices(func(vid *WrappedTx) bool {
			if vid.ID() == old {
				pc.SetFlagsUp(vid, FlagPastConeVertexCheckedInTheState|FlagPastConeVertexInTheState|FlagPastConeVertexDefined)
				return false
			}
			return true
		})
	}
	for vid, flags := range pcb.vertices {
		if vid.ID() != *pcb.baselineBranchID {
			// closure defers expensive pcb.Lines() — only evaluated if assertion fails (via lazyargs.Eval)
			pc.Assertf(flags.FlagsUp(FlagPastConeVertexKnown|FlagPastConeVertexDefined), "inconsistent flag in merged past cone: %s\n%s\n%s",
				flags.String, vid.IDShortString, func() string { return pcb.Lines("    ").String() })
		}
		if !flags.FlagsUp(FlagPastConeVertexInTheState) {
			// if vertex is in the state of the appended past cone, it will be in the state of the new baseline
			// When vertex not in appended baseline, check if it didn't become known in the new one
			if br.BranchKnowsTransaction(*pc.baselineBranchID, vid.id) {
				// Rooted in the target baseline's state, hence terminal and defined. This must set
				// Defined for the same reason the reconcile and baseline-swap paths above do: the
				// source cone's own baseline arrives Known-only (it was exempt as a baseline there),
				// and here it is an ordinary vertex that no longer enjoys that exemption. Left
				// undefined it would block the target cone forever, since nothing revisits a vertex
				// that is already in the state. For every other vertex Defined is already up.
				flags |= FlagPastConeVertexCheckedInTheState | FlagPastConeVertexInTheState | FlagPastConeVertexDefined
			}
		}
		// it will also create a new entry in the target past cone if necessary
		// FlagPastConeDirectCost is masked out: merged transactions don't contribute to direct attachment cost
		// (they were already accounted for in the source attacher's cost)
		pc.markVertexWithFlags(vid, flags & ^FlagPastConeVertexAskedForPoke & ^FlagPastConeDirectCost)
	}
	return true
}

// CheckFinalPastCone check determinism consistency of the past cone
// If rootVid == nil, past cone must be fully deterministic
func (pc *PastCone) CheckFinalPastCone(getStateReader func(branchID base.TransactionID) multistate.StateReader) (err error) {
	if pc.delta != nil {
		return fmt.Errorf("CheckFinalPastCone: past cone has uncommitted delta")
	}
	if pc.ContainsUndefined() {
		return fmt.Errorf("CheckFinalPastCone: still contains undefined Vertices")
	}

	// should be at least one 'rooted' output (ledger baselineCoverage must be > 0)
	if !pc.hasRooted() {
		return fmt.Errorf("CheckFinalPastCone: at least one rooted output is expected")
	}
	if len(pc.vertices) == 0 {
		return fmt.Errorf("CheckFinalPastCone: 'vertices' is empty")
	}
	for vid := range pc.vertices {
		if err = pc.checkFinalFlags(vid); err != nil {
			return
		}
		// The Bad status is global to the node and baseline-agnostic, while a rooted vertex is one this
		// past cone read out of its baseline's committed state and never validated. A committed
		// transaction can still carry Bad from an attempt on another baseline — the state it is already
		// part of reports its inputs as spent. The committed state is the stronger evidence, so a rooted
		// vertex is not judged by that flag.
		if !pc.Flags(vid).FlagsUp(FlagPastConeVertexInTheState) && vid.GetTxStatus() == Bad {
			return fmt.Errorf("BAD vertex in the past cone: %s", vid.IDShortString())
		}
		// We used to also Unwrap the Vertex here and call v.NumMissingInputs() as a
		// belt-and-suspenders check that v.Inputs was populated. That read races with
		// GC's ConvertToDetached → UnReferenceDependencies (clears v.Inputs) and
		// ReattachVertexNoLock (installs a fresh Vertex with nil-init Inputs). Under
		// load this fired false-positive even though the dependency vid was still in
		// the past cone with FlagPastConeVertexDefined set. The past cone's own
		// bookkeeping (checkFinalFlags above) is the source of truth for "all
		// dependencies present"; the Vertex-state read added nothing but a race.
	}
	if conflict, ctxErr := pc.CheckConflicts(context.Background(), getStateReader); ctxErr != nil {
		return ctxErr
	} else if conflict != nil {
		return fmt.Errorf("past cone %s contains double-spent output %s", pc.name, conflict.IDStringShort())
	}
	return nil
}

func (pc *PastCone) checkFinalFlags(vid *WrappedTx) error {
	util.Assertf(pc.baselineBranchID != nil, "checkFinalFlags: pc.baseline != nil")
	if vid.ID() == *pc.baselineBranchID {
		return nil
	}

	flags := pc.Flags(vid)
	wrongFlag := ""

	pc.Assertf(pc.baselineBranchID != nil, "checkFinalFlags: pc.baseline != nil")

	switch {
	case !flags.FlagsUp(FlagPastConeVertexKnown):
		wrongFlag = "FlagPastConeVertexKnown"
	case !flags.FlagsUp(FlagPastConeVertexDefined):
		wrongFlag = "FlagPastConeVertexDefined"
	case flags.FlagsUp(FlagPastConeVertexInTheState):
		if !flags.FlagsUp(FlagPastConeVertexCheckedInTheState) {
			wrongFlag = "FlagPastConeVertexCheckedInTheState"
		}
	case vid.IsBranchTransaction():
		// A non-baseline branch can legitimately appear in the past cone when a transaction
		// in the cone consumes an output from a competing branch at the same slot.
		// This is normal during multi-sequencer operation with concurrent forks.
		// Only flag it as inconsistent if there's no baseline at all and the branch isn't the tip.
		if pc.baselineBranchID == nil {
			if vid.ID() != pc.tip.ID() {
				return fmt.Errorf("checkFinalFlags: inconsistent baseline 1 %s", vid.IDShortString())
			}
		}
	}
	if wrongFlag != "" {
		return fmt.Errorf("checkFinalFlags: wrong %s flag  %08b in %s", wrongFlag, flags, vid.IDShortString())
	}
	return nil
}

func (pc *PastCone) CloneForDebugOnly(env global.Logging, name string) *PastCone {
	pc.Assertf(pc.delta == nil, "pc.delta == nil")
	ret := NewPastCone(env, pc.tip, pc.txTs, name+"_debug_clone")
	ret.baselineBranchID = pc.baselineBranchID
	ret.vertices = maps.Clone(pc.vertices)
	ret.virtuallyConsumed = make(map[*WrappedTx]set.Set[byte])
	for vid, consumedIndices := range pc.virtuallyConsumed {
		ret.virtuallyConsumed[vid] = consumedIndices.Clone()
	}
	return ret
}

// CheckConflicts returns double-spent output (conflict) or nil if the past cone is consistent.
// Returns context error if the context is cancelled or its deadline exceeded during iteration.
// The complexity is O(NxM) where N is number of vertices and M is an average number of conflicts in the UTXO tangle
// Practically, it is linear wrt the number of vertices because M is 1 or close to 1.
func (pc *PastCone) CheckConflicts(ctx context.Context, getStateReader func(branchID base.TransactionID) multistate.StateReader) (conflict *WrappedOutput, err error) {
	// detect orphaned branches before checking individual vertices —
	// the per-vertex check misses conflicts when the stem producer is not in pc.vertices
	if orphanConflict := pc._detectOrphanedBranch(); orphanConflict != nil {
		conflict = orphanConflict
		return
	}

	rdr := getStateReader(*pc.GetBaseline())
	if util.IsNil(rdr) {
		err = pc.baselineStateNotAvailable()
		return
	}
	var raised []*WrappedTx
	pc.forAllVertices(func(vid *WrappedTx) bool {
		if e := ctx.Err(); e != nil {
			err = e
			return false
		}
		conflict, _ = pc._checkVertex(vid, rdr, &raised)
		return conflict == nil
	})
	if conflict == nil && err == nil {
		conflict, err = pc._recheckRaised(ctx, raised, rdr)
	}
	return
}

// _recheckRaised checks again the vertices the safety net in _checkVertex raised to in-the-state during a
// pass. Raising changes the verdict on the raised vertex itself: its outputs are then checked against the
// baseline state, and the pass may have checked it before it was raised. A vertex is raised at most once,
// so the loop ends.
func (pc *PastCone) _recheckRaised(ctx context.Context, raised []*WrappedTx, rdr multistate.StateReader) (*WrappedOutput, error) {
	for len(raised) > 0 {
		again := raised
		raised = nil
		for _, vid := range again {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if conflict, _ := pc._checkVertex(vid, rdr, &raised); conflict != nil {
				return conflict, nil
			}
		}
	}
	return nil, nil
}

// CheckAndClean iterates past cone, checks for conflicts and removes those vertices
// that have consumers and all consumers are already in the state.
// Returns context error if the context is cancelled or its deadline exceeded during iteration.
// pending (when non-nil) is a not-in-state branch ON the tip's own lineage that the tip/baseline
// depends on but that has not been committed yet — a catch-up ordering artifact, not a fork (see
// _removeOrphanedBranchSubtrees). The caller waits for it to commit and retries, rather than failing.
func (pc *PastCone) CheckAndClean(ctx context.Context, getStateReader func(branchID base.TransactionID) multistate.StateReader) (conflict *WrappedOutput, pending *WrappedTx, err error) {
	pc.Assertf(pc.baselineBranchID != nil, "pc.baseline!=nil")
	pc.Assertf(len(pc.virtuallyConsumed) == 0, "len(pb.virtuallyConsumed)==0")
	pc.Assertf(pc.delta == nil, "pc.delta == nil")

	var canBeRemoved bool

	// Phase 1: detect and remove orphaned branch subtrees.
	// An orphaned branch is a not-in-state branch vertex that is neither the baseline nor the tip.
	// It indicates a competing branch chain that leaked into the past cone through transitive
	// PastConeBase merges or the Good+InTheState+nil-PastConeBase code path.
	// Removing the orphaned branch alone is not enough — all not-in-state vertices that
	// transitively consume its outputs must also be removed, otherwise Mutations() would
	// generate ADD mutations without corresponding DELs (conservation invariant violation).
	if n, orphanConflict, pendingBranch := pc._removeOrphanedBranchSubtrees(); orphanConflict != nil {
		// tip or baseline depends on a genuinely dead (Bad) orphaned branch — the past cone is invalid
		conflict = orphanConflict
		return
	} else if pendingBranch != nil {
		// tip or baseline depends on a not-yet-committed canonical branch on its own lineage —
		// signal the caller to wait for its commit instead of failing
		pending = pendingBranch
		return
	} else if n > 0 {
		pc.Log().Warnf("CheckAndClean %s: removed %d orphaned vertices from past cone", pc.name, n)
	}

	// Phase 2: check for conflicts and remove rooted vertices that contribute nothing to the
	// delta (see _checkVertex). Branches are NOT exempt: ancestor branches are exactly the
	// dead-weight rooted vertices that accumulate per-slot via MergePastCone and leaked the
	// memDAG. The old per-branch exemption (f860eac7) was a stopgap superseded the same day by
	// Phase 1 (_removeOrphanedBranchSubtrees, 027da26a), which catches competing same-slot
	// branches structurally regardless of whether rooted branches are present. The baseline
	// branch and the tip are always kept (the inTheState guard already excludes the not-rooted
	// tip, but we keep the explicit guard for safety).
	rdr := getStateReader(*pc.GetBaseline())
	if util.IsNil(rdr) {
		err = pc.baselineStateNotAvailable()
		return
	}
	var raised []*WrappedTx
	for vid, flags := range pc.vertices {
		if e := ctx.Err(); e != nil {
			err = e
			return
		}
		if vid != pc.tip && vid.ID() != *pc.baselineBranchID {
			pc.Assertf(flags.FlagsUp(FlagPastConeVertexKnown|FlagPastConeVertexDefined|FlagPastConeVertexCheckedInTheState), "wrong flag in %s", vid.IDShortString)
		}
		conflict, canBeRemoved = pc._checkVertex(vid, rdr, &raised)
		if conflict != nil {
			return
		}
		if canBeRemoved && vid != pc.tip && vid.ID() != *pc.baselineBranchID {
			delete(pc.vertices, vid)
		}
	}
	conflict, err = pc._recheckRaised(ctx, raised, rdr)
	return
}

// _removeOrphanedBranchSubtrees detects competing branches in the past cone and removes
// them together with all not-in-state vertices that transitively depend on their outputs.
// Returns the number of removed vertices, a conflict output if the tip depends on a genuinely
// dead (Bad) orphan, and a pending branch if the tip depends on a not-yet-committed canonical one.
//
// A branch vertex is orphaned if it is not-in-state, not the baseline, and not the tip.
// In a valid past cone only two branches can be not-in-state: the baseline (state boundary)
// and the tip (being committed). Any other not-in-state branch is either from a competing fork
// that leaked in through PastConeBase merges, or — during catch-up — a canonical branch on the
// tip's own lineage that the in-order commit has not reached yet (gossip attached this tx ahead
// of its baseline branch). These two cases are structurally identical, so they are told apart by
// status: a Bad branch is the dead fork; any other (Good/solidifying) branch is the pending one.
//
// If the tip or baseline transitively consumes from an orphaned branch, the past cone cannot be
// committed as-is: a Bad orphan makes it invalid (conflict); a not-Bad one only means "not yet"
// (pending — the caller waits for that branch to commit, then retries).
func (pc *PastCone) _removeOrphanedBranchSubtrees() (int, *WrappedOutput, *WrappedTx) {
	// Step 1: seed the orphan set with competing branches
	orphans := set.New[*WrappedTx]()
	for vid := range pc.vertices {
		if !vid.IsBranchTransaction() {
			continue
		}
		if pc.IsInTheState(vid) {
			continue
		}
		if vid == pc.tip {
			continue
		}
		if pc.baselineBranchID != nil && vid.ID() == *pc.baselineBranchID {
			continue
		}
		orphans.Insert(vid)
	}
	if len(orphans) == 0 {
		return 0, nil, nil
	}

	// Step 2: propagate forward — any not-in-state vertex that consumes an output
	// produced by an orphan is itself orphaned.
	// If the tip or baseline consumes from an orphan, the past cone is invalid.
	changed := true
	for changed {
		changed = false
		for orphan := range orphans {
			byIdx := pc.consumersByOutputIndex(orphan)
			for _, consumers := range byIdx {
				for _, consumer := range consumers {
					if consumer == nil || pc.IsInTheState(consumer) || orphans.Contains(consumer) {
						continue
					}
					if consumer == pc.tip || (pc.baselineBranchID != nil && consumer.ID() == *pc.baselineBranchID) {
						// the tip or baseline depends on this orphaned branch. A Bad branch is a dead
						// fork -> the past cone is invalid (conflict). Any other status means it is the
						// canonical branch on the tip's lineage, committed momentarily after the tip was
						// attached (catch-up ordering) -> pending, the caller waits for its commit.
						if orphan.IsBad() {
							conflictOut := WrappedOutput{VID: orphan, Index: 0}
							return 0, &conflictOut, nil
						}
						return 0, nil, orphan
					}
					orphans.Insert(consumer)
					changed = true
				}
			}
		}
	}

	// Step 3: remove all orphaned vertices from the past cone
	for vid := range orphans {
		delete(pc.vertices, vid)
	}
	return len(orphans), nil, nil
}

// _detectOrphanedBranch returns a conflict if any orphaned branch exists in the past cone.
// Read-only: does not modify pc.vertices. Safe to call during an active delta.
func (pc *PastCone) _detectOrphanedBranch() *WrappedOutput {
	var found *WrappedOutput
	pc.forAllVertices(func(vid *WrappedTx) bool {
		if !vid.IsBranchTransaction() || pc.IsInTheState(vid) {
			return true
		}
		if vid == pc.tip {
			return true
		}
		if pc.baselineBranchID != nil && vid.ID() == *pc.baselineBranchID {
			return true
		}
		found = &WrappedOutput{VID: vid, Index: 0}
		return false
	})
	return found
}

// _checkVertex appends to raised each consumer the safety net raises to in-the-state.
func (pc *PastCone) _checkVertex(vid *WrappedTx, stateReader multistate.StateReader, raised *[]*WrappedTx) (doubleSpend *WrappedOutput, canBeRemoved bool) {
	allConsumersAreInTheState := true
	inTheState := pc.IsInTheState(vid)
	byIdx := pc.consumersByOutputIndex(vid)
	for idx, consumers := range byIdx {
		wOut := WrappedOutput{VID: vid, Index: idx}
		pc.Assertf(len(consumers) > 0, "len(consumers) > 0")
		if len(consumers) != 1 {
			return &wOut, false
		}
		if pc.IsInTheState(consumers[0]) {
			continue
		}
		// Safety net for the stale-negative case in kb/dag_semantics.md: the consumer flag may be
		// stale S- (CheckedInTheState=true, InTheState=false) against an older baseline,
		// even though this past cone's baseline has the consumer committed. Verify
		// against the live Branches index and upgrade the flag in place so the
		// conflict-check path matches the state-trie ground truth. Only fires on the
		// rare fall-through from the flag cache, so the hot loop stays flag-cached.
		if consumers[0] != nil && pc.baselineKnowsTx(consumers[0].ID()) {
			pc.UpgradeToInTheState(consumers[0])
			*raised = append(*raised, consumers[0])
			continue
		}
		// virtual consumer nil is never in the state
		allConsumersAreInTheState = false
		if inTheState && !stateReader.HasUTXO(wOut.DecodeID()) {
			return &wOut, false
		}
	}
	// Removable iff the vertex is ROOTED (already in the baseline state) and no not-rooted
	// transaction consumes any of its outputs — then it contributes nothing to the past-cone
	// delta (coverage/mutations). This covers the byIdx==0 case (allConsumersAreInTheState
	// stays true when there are no in-cone consumers): a rooted vertex with no in-cone consumer
	// is dead weight. The old `len(byIdx) > 0` guard wrongly kept exactly those, which let
	// ancestor branches (stem consumed by the next branch, not in pc.vertices) accumulate.
	// The inTheState guard is essential: without it the tip and not-rooted delta leaves (which
	// Mutations() must commit) would be removed, violating conservation.
	canBeRemoved = inTheState && allConsumersAreInTheState
	return
}

func (pc *PastCone) SlotInflation() (ret uint64) {
	pc.Assertf(pc.delta == nil, "pc.delta == nil")
	for vid := range pc.vertices {
		if pc.isNotInTheState(vid) {
			ret += vid.InflationAmount()
		}
	}
	return
}

// CoverageDeltaRaw is not adjusted for sequencer output. Function does not check the consistency of the past cone.
// Calculates coverage by checking them right in the state. For chained outputs adds non-frozen coverage .
// Accounts for the frozen coverage in sequencer outputs.
// Returns the total coverage delta.
func (pc *PastCone) CoverageDeltaRaw(ctx context.Context, getStateReader func(branchID base.TransactionID) multistate.StateReader) (delta uint64, err error) {
	pc.Assertf(pc.delta == nil, "pc.delta == nil")
	pc.Assertf(pc.baselineBranchID != nil, "pc.baseline != nil")

	rdr := getStateReader(*pc.GetBaseline())
	if util.IsNil(rdr) {
		err = pc.baselineStateNotAvailable()
		return
	}
	for vid := range pc.vertices {
		if e := ctx.Err(); e != nil {
			err = e
			return
		}
		for _, idx := range pc.consumedUTXOIndices(vid) {
			oid := vid.OutputID(idx)
			if o := multistate.GetOutputFromStateReader(rdr, oid); o != nil {
				delta += ledger.Coverage(o, oid, pc.txTs)
			}
		}
	}
	return
}

// AdjustedCoverageDeltaRaw is the adjusted coverage delta of kb/dag_semantics.md (adjusted coverage; design
// and derivation in kb/coverage_adjustment.md), not
// adjusted for the baseline's sequencer output: the weight of every output consumed by a member of the
// inside set and produced outside it, i.e. the value entering the baseline's own history, counted once.
// A delta transaction's outputs count without the inflation the transaction minted.
// The inside set is the tip, the delta's sequencer transactions whose baseline is this cone's baseline,
// and, transitively, every delta transaction consuming an output of a member and every non-sequencer
// delta transaction one of whose outputs a member consumes.
//
// ok is false when the cone holds a delta sequencer transaction without its transaction body: then
// descent cannot be decided from transactions and no value is returned (no partial result is kept).
// txTs is the timestamp of the transaction being scored. Outputs handed in can be of its own slot,
// so it must be the real one: an incremental attacher's past cone carries only the slot start.
//
// With reference, the coverage delta of the baseline branch, the delta is counted over the shared
// part only (kb/dag_semantics.md, shared part of a branch's delta): the inside set keeps only shared
// transactions and the tip is not a member, since nobody else holds what only the tip takes in.
// counted tells whether an output's weight entered the delta: it is consumed by a member.
func (pc *PastCone) AdjustedCoverageDeltaRaw(txTs base.LedgerTime, reference *uint64) (delta uint64, counted func(WrappedOutput) bool, ok bool) {
	pc.Assertf(pc.delta == nil, "pc.delta == nil")
	pc.Assertf(pc.baselineBranchID != nil, "pc.baseline != nil")

	baseline := *pc.baselineBranchID
	// the delta's sequencer transactions of the baseline's slot or later, by ID: the only ones a
	// direction walk can pass through (an older one, or one rooted in the baseline, is outside)
	seqByID := make(map[base.TransactionID]*WrappedTx)
	for vid := range pc.vertices {
		if vid.IsSequencerTransaction() && !pc.IsInTheState(vid) && vid.Slot() >= baseline.Slot() {
			seqByID[vid.ID()] = vid
		}
	}
	descends := make(map[*WrappedTx]bool)
	ok = true
	// descendsFromBaseline follows baseline directions from a delta sequencer transaction to the branch
	// they reach. A non-branch direction is a sequencer transaction of the same slot, so the walk stays
	// within one slot until it reaches a branch: an explicit baseline, or the branch of that slot. The
	// only branches of a valid cone are its baseline and its tip (Mutations asserts it), so the walk
	// descends exactly when it reaches the baseline.
	var descendsFromBaseline func(vid *WrappedTx) bool
	descendsFromBaseline = func(vid *WrappedTx) bool {
		if r, found := descends[vid]; found {
			return r
		}
		var ret bool
		if tx := vid.GetTransaction(); tx == nil {
			ok = false
		} else if dir, err := tx.BaselineDirection(); err == nil {
			if dir.IsBranchTransaction() {
				ret = dir == baseline
			} else if next := seqByID[dir]; next != nil {
				ret = descendsFromBaseline(next)
			}
			// otherwise the direction is not in the delta: it is in the baseline's own past, older
			// than the baseline, and so is the branch it leads to
		}
		descends[vid] = ret
		return ret
	}

	// the delta in ascending timestamp order, and the consumers of each vertex's outputs (also of the
	// rooted ones), read once
	var order []*WrappedTx
	consumersOf := make(map[*WrappedTx]map[byte][]*WrappedTx)
	pc.forAllVertices(func(vid *WrappedTx) bool {
		consumersOf[vid] = pc.consumersByOutputIndex(vid)
		if !pc.IsInTheState(vid) {
			order = append(order, vid)
		}
		return true
	}, true)

	var shared set.Set[*WrappedTx]
	if reference != nil {
		var walked bool
		if shared, walked = pc.sharedPart(txTs, order, consumersOf, seqByID, descendsFromBaseline, *reference); !walked {
			return 0, nil, false
		}
	}
	member := func(vid *WrappedTx) bool {
		return shared == nil || shared.Contains(vid)
	}

	inside := set.New[*WrappedTx]()
	isInside := func(consumer *WrappedTx) bool {
		// a nil consumer is the transaction being built by an incremental attacher
		return (shared == nil && (consumer == nil || consumer == pc.tip)) || inside.Contains(consumer)
	}
	// Membership spreads forward, to consumers of members, and backward, to the non-sequencer
	// producers of members: a payment a member consumes counts its own spends, as in the classical
	// coverage. Sequencer history of another lineage never joins backward, which is what the
	// adjustment is for. Both rules only add members, so the passes repeat until nothing changes;
	// a transaction is later than its inputs, so each pass in timestamp order reaches far.
	for changed := true; changed; {
		changed = false
		for _, vid := range order {
			if !inside.Contains(vid) && member(vid) && ((vid == pc.tip && shared == nil) || (seqByID[vid.ID()] == vid && descendsFromBaseline(vid))) {
				inside.Insert(vid)
				changed = true
			}
			if !inside.Contains(vid) {
				continue
			}
			for _, consumers := range consumersOf[vid] {
				for _, c := range consumers {
					if c != nil && !pc.IsInTheState(c) && !inside.Contains(c) && member(c) {
						inside.Insert(c)
						changed = true
					}
				}
			}
		}
		for i := len(order) - 1; i >= 0; i-- {
			vid := order[i]
			if inside.Contains(vid) || vid.IsSequencerTransaction() {
				continue
			}
		consumed:
			for _, consumers := range consumersOf[vid] {
				for _, c := range consumers {
					if isInside(c) {
						inside.Insert(vid)
						changed = true
						break consumed
					}
				}
			}
		}
	}
	if !ok {
		return 0, nil, false
	}

	// count the outputs where value enters the inside set: produced by a rooted or outside
	// transaction, consumed by a member
	for vid := range pc.vertices {
		if vid == pc.tip || inside.Contains(vid) {
			continue
		}
		var handedIn uint64
		for idx, consumers := range consumersOf[vid] {
			for _, c := range consumers {
				if isInside(c) {
					handedIn += ledger.Coverage(vid.MustOutputAt(idx), vid.OutputID(idx), txTs)
					break
				}
			}
		}
		if !pc.IsInTheState(vid) {
			// What a delta transaction minted (a mine reward, chain inflation) is not on the ledger
			// yet, and the classical coverage does not count it either. It is taken off per
			// transaction, not per output: a mine transit declares its reward's inflation on the mine
			// chain output, not on the reward it hands in.
			handedIn -= min(handedIn, vid.InflationAmount())
		}
		delta += handedIn
	}
	counted = func(o WrappedOutput) bool {
		return slices.ContainsFunc(consumersOf[o.VID][o.Index], isInside)
	}
	return delta, counted, true
}

// SharedContentLastTick is the last tick of a slot whose content can be shared in the next slot's
// branches (kb/dag_semantics.md, shared part of a branch's delta).
var SharedContentLastTick uint8 = 100

// SpentMilestoneSlot is the first slot whose branches leave out the chains that ended inside their
// delta: capital moved from an ended chain into another one within the slot would count with both, in
// the shared part of the score and in the ranking of the oracle data. Both the score and the oracle
// commitment depend on it, so it is a constant of the node release, every node switching at the same
// slot (12:02:58 UTC 2026-12-28); a variable only so that tests and rehearsals can set it.
var SpentMilestoneSlot uint32 = 601000

// chainEnded tells if the chain of the milestone, the latest counted of its chain in the delta, ended
// there: its sequencer output is spent by a transaction which is not a milestone of the same chain. What
// the branch itself spends does not count: while the branch is being built its consumer is nil, and the
// builder and the verifier must agree.
func chainEnded(ms *WrappedTx, consumers map[byte][]*WrappedTx) bool {
	return slices.ContainsFunc(consumers[ms.SequencerWrappedOutput().Index], func(c *WrappedTx) bool {
		if c == nil || c.IsBranchTransaction() {
			return false
		}
		id := c.SequencerID.Load()
		return !c.IsSequencerTransaction() || id == nil || *id != *ms.SequencerID.Load()
	})
}

// sharedPart is the set of delta transactions whose support is above half the reference: the weight
// of the chains whose latest milestone on the baseline contains a transaction, a chain weighing what
// the sequencer output of its latest milestone presents. A cone is conflict-free, so it holds one line
// of each chain, and support never decreases toward the past, so the set is closed under the past
// cone. The tip does not support anything, and neither does its chain predecessor, the branch's own
// final: no sibling can contain another issuer's final, so counting it would weigh content with the
// issuer's capital in its own branch only. For the tip's chain the latest milestone is the one before.
// A milestone of any chain held back and published too late for others to take in counts the same way,
// but in a past cone it looks exactly like a slow honest one, and who runs which chain is not on the
// ledger: the sequencer's late-arrival policy, on arrival times, covers it (kb/shared_coverage.md).
// Content of the slot before txTs stamped after SharedContentLastTick is never shared: there it is
// near the end of the slot, where a milestone the issuer withholds can still count with its weight
// while honest milestones have had no time to take the content in.
// From SpentMilestoneSlot a chain which ended in the delta supports nothing: its capital is elsewhere.
// ok is false when a milestone to read has no transaction body.
func (pc *PastCone) sharedPart(txTs base.LedgerTime, order []*WrappedTx, consumersOf map[*WrappedTx]map[byte][]*WrappedTx,
	seqByID map[base.TransactionID]*WrappedTx, descendsFromBaseline func(*WrappedTx) bool,
	reference uint64) (set.Set[*WrappedTx], bool) {

	// the tip's chain predecessor: the milestone whose sequencer output the tip consumes (a nil consumer
	// is the transaction an incremental attacher builds)
	ownFinal := func(vid *WrappedTx) bool {
		return slices.ContainsFunc(consumersOf[vid][vid.SequencerWrappedOutput().Index], func(c *WrappedTx) bool {
			return c == nil || c == pc.tip
		})
	}
	latest := make(map[base.ChainID]*WrappedTx)
	for _, vid := range seqByID {
		if vid == pc.tip || vid.IsBranchTransaction() || !descendsFromBaseline(vid) || ownFinal(vid) {
			continue
		}
		seqID := vid.SequencerID.Load()
		if seqID == nil {
			continue
		}
		if cur := latest[*seqID]; cur == nil || vid.Timestamp().After(cur.Timestamp()) {
			latest[*seqID] = vid
		}
	}

	// the delta transactions each delta transaction depends on: the producers of its inputs and, for a
	// sequencer transaction, the transactions it endorses
	inDelta := make(map[base.TransactionID]*WrappedTx, len(order))
	for _, vid := range order {
		inDelta[vid.ID()] = vid
	}
	dependsOn := make(map[*WrappedTx][]*WrappedTx)
	for _, vid := range order {
		for _, consumers := range consumersOf[vid] {
			for _, c := range consumers {
				if c != nil {
					dependsOn[c] = append(dependsOn[c], vid)
				}
			}
		}
	}

	support := make(map[*WrappedTx]uint64)
	for _, ms := range latest {
		if txTs.Slot >= SpentMilestoneSlot && chainEnded(ms, consumersOf[ms]) {
			continue
		}
		tx := ms.GetTransaction()
		if tx == nil {
			return nil, false
		}
		seqOut := tx.SequencerOutput()
		c := ledger.Coverage(seqOut.Output, seqOut.ID, ms.Timestamp())
		visited := set.New[*WrappedTx]()
		for stack := []*WrappedTx{ms}; len(stack) > 0; {
			vid := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if visited.Contains(vid) {
				continue
			}
			visited.Insert(vid)
			support[vid] += c
			stack = append(stack, dependsOn[vid]...)
			if vid.IsSequencerTransaction() {
				tx := vid.GetTransaction()
				if tx == nil {
					return nil, false
				}
				tx.ForEachEndorsement(func(_ byte, txid base.TransactionID) bool {
					if e := inDelta[txid]; e != nil {
						stack = append(stack, e)
					}
					return true
				})
			}
		}
	}

	ret := set.New[*WrappedTx]()
	for vid, sup := range support {
		// twice the support above the reference; a zero reference shares nothing
		if reference > 0 && sup > reference/2 && (vid.Slot()+1 != txTs.Slot || vid.Timestamp().Tick <= SharedContentLastTick) {
			ret.Insert(vid)
		}
	}
	return ret, true
}

// SequencerFrozenCoverageDelta returns the signed change, over this branch's
// past-cone delta, in the total tokens frozen by delegations across all
// sequencer chains. It is the mutation-set form (same iteration as Mutations)
// of Σ over delta sequencer transitions of (succ.frozenCoverage[0] -
// pred.frozenCoverage[0]):
//
//	+ frozenCoverage[0] of produced-and-unspent sequencer tips (ADD mutations)
//	- frozenCoverage[0] of spent baseline sequencer tips        (DEL mutations)
//
// Only sequencer outputs are counted: the sequencer aggregates the frozen
// coverage of the delegations targeting it (a delegation output mirrors the
// same value on itself, so counting both would double-count). Regular chains
// and foundries carry an all-zero frozen vector, so they contribute 0.
//
// Accumulated onto the baseline branch's FrozenCoverage it yields the total
// frozen tokens at this branch (telescoping; see kb/archive/shipped/frozen_coverage.md).
func (pc *PastCone) SequencerFrozenCoverageDelta() (delta int64) {
	for vid := range pc.vertices {
		if pc.IsInTheState(vid) {
			// DEL: baseline tips spent by a not-in-the-state consumer. A nil consumer is
			// the virtual consumption by the transaction being built, never in the state:
			// a branch built directly on the baseline branch's own sequencer output, as a
			// sequencer resuming on its latest reliable branch does, must DEL that output
			// here, since the builder ADDs the new tip on top of the accumulated total.
			for idx, consumers := range pc.consumersByOutputIndex(vid) {
				pc.Assertf(len(consumers) == 1, "SequencerFrozenCoverageDelta: len(consumers)==1")
				if consumers[0] == nil || pc.isNotInTheState(consumers[0]) {
					if o := vid.MustOutputAt(idx); o.IsSequencerOutput() {
						delta -= o.FrozenCoverage(0)
					}
				}
			}
		} else {
			// ADD: produced-and-unspent tips
			for _, idx := range pc.producedIndices(vid) {
				if o := vid.MustOutputAt(idx); o.IsSequencerOutput() {
					delta += o.FrozenCoverage(0)
				}
			}
		}
	}
	return
}

func (pc *PastCone) IsConsumed(wOut WrappedOutput) bool {
	return len(pc.findConsumersOf(wOut)) > 0
}

// UndefinedList returns the vertices that keep the past cone incomplete. It mirrors the
// exemptions of ContainsUndefined — the tip and the baseline are legitimately undefined —
// so the list reports only vertices that actually block, and an empty list means the same
// thing as ContainsUndefined() == false.
func (pc *PastCone) UndefinedList() []*WrappedTx {
	pc.Assertf(pc.delta == nil, "pc.delta==nil")

	ret := make([]*WrappedTx, 0)
	for vid, flags := range pc.vertices {
		if vid == pc.tip {
			continue
		}
		if pc.baselineBranchID != nil && *pc.baselineBranchID == vid.ID() {
			continue
		}
		if !flags.FlagsUp(FlagPastConeVertexDefined) {
			ret = append(ret, vid)
		}
	}
	sort.Slice(ret, func(i, j int) bool {
		return ret[i].Timestamp().Before(ret[j].Timestamp())
	})
	return ret
}

func (pc *PastCone) UndefinedListLines(prefix ...string) *lines.Lines {
	ret := lines.New(prefix...)
	for _, vid := range pc.UndefinedList() {
		ret.Add(vid.IDVeryShort())
	}
	return ret
}

func (pc *PastCone) NumVertices() int {
	pc.Assertf(pc.delta == nil, "pc.delta == nil")
	return len(pc.vertices)
}

// NumNewTransactions counts vertices in the past cone that are NOT in the
// baseline state — i.e. transactions that THIS branch is committing for the
// first time. Matches `MutationStats.NumConfirmedTransactions` from Mutations(), but
// without building the full mutation set.
func (pc *PastCone) NumNewTransactions() (numTx int) {
	pc.Assertf(pc.delta == nil, "pc.delta == nil")
	for vid := range pc.vertices {
		if pc.isNotInTheState(vid) {
			numTx++
		}
	}
	return
}

// DAGDeltaValues are the values a branch's stem carries about its delta: the counts of the
// DAGDeltaData tuple and the oracle data (kb/oracle_data.md).
type DAGDeltaValues struct {
	// NumTx is the number of new (non-rooted) transactions, NumSeqTx how many of them are sequencer
	// transactions and NumSeq the number of distinct sequencers among those.
	NumTx, NumSeqTx, NumSeq int
	// Oracle is the oracle data of the delta, empty when nothing is declared.
	Oracle *oracle.Data
}

// DAGDeltaValues computes, in one pass over the delta, every value of DAGDeltaValues, so the branch
// builder and the verifying attacher derive them the same way.
//
// includeSeq pre-seeds the distinct-sequencer set. The branch builder passes its own sequencer ID so
// the predicted numSeq matches the verifying attacher, whose past cone already contains the branch
// transaction itself (and thus its sequencer). It affects numSeq only.
//
// The oracle data reads the declaration of every non-branch sequencer transaction of the delta, the
// latest declaring one of each sequencer counting with the capital of its sequencer output; from
// SpentMilestoneSlot with the capital of the sequencer's latest milestone, declaring or not, and not at
// all when the chain ended in the delta. A
// declaration exists only in a transaction's bytes, so ok is false when a sequencer transaction of
// the delta has no body, as in a vertex briefly detached by a concurrent reattachment: the values are
// then not defined and the caller retries.
func (pc *PastCone) DAGDeltaValues(includeSeq ...base.ChainID) (ret DAGDeltaValues, ok bool) {
	pc.Assertf(pc.delta == nil, "pc.delta == nil")
	type declaring struct {
		vid   *WrappedTx
		pairs []oracle.Pair
		seqID base.ChainID
		out   *ledger.OutputWithID
	}
	seen := set.New[base.ChainID](includeSeq...)
	latest := make(map[base.ChainID]declaring)
	latestMs := make(map[base.ChainID]*WrappedTx)
	for vid := range pc.vertices {
		if !pc.isNotInTheState(vid) {
			continue
		}
		ret.NumTx++
		if !vid.IsSequencerTransaction() {
			continue
		}
		ret.NumSeqTx++
		p := vid.SequencerID.Load()
		if p != nil {
			seen.Insert(*p)
		}
		if vid.IsBranchTransaction() {
			continue // branches declare nothing
		}
		tx := vid.GetTransaction()
		if tx == nil || p == nil {
			return ret, false
		}
		if cur := latestMs[*p]; cur == nil || vid.Timestamp().After(cur.Timestamp()) {
			latestMs[*p] = vid
		}
		seqOut := tx.SequencerOutput()
		pairs := oracle.DeclaredSet(ledger.SeqOracleDeclarationOf(seqOut.Output))
		if len(pairs) == 0 {
			continue
		}
		if cur, has := latest[*p]; !has || vid.Timestamp().After(cur.vid.Timestamp()) {
			latest[*p] = declaring{vid: vid, pairs: pairs, seqID: *p, out: seqOut}
		}
	}
	ret.NumSeq = len(seen)
	decls := make([]oracle.Declaration, 0, len(latest))
	for _, d := range latest {
		if pc.txTs.Slot >= SpentMilestoneSlot {
			ms := latestMs[d.seqID]
			if chainEnded(ms, pc.consumersByOutputIndex(ms)) {
				continue
			}
			tx := ms.GetTransaction()
			if tx == nil {
				return ret, false
			}
			d.vid, d.out = ms, tx.SequencerOutput()
		}
		decls = append(decls, oracle.Declaration{
			SequencerID: d.seqID,
			Pairs:       d.pairs,
			Capital:     ledger.Coverage(d.out.Output, d.out.ID, d.vid.Timestamp()),
			OwnCapital:  d.out.Output.TokenBalance(),
		})
	}
	ret.Oracle = oracle.Build(decls)
	return ret, true
}

func (pc *PastCone) Dispose() {
	if pc == nil {
		return
	}
	pc.tip = nil
	pc.PastConeBase.Dispose()
	pc.PastConeBase = nil
	if pc.delta != nil {
		pc.delta.Dispose()
	}
	pc.delta = nil
}

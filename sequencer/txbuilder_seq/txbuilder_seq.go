package txbuilder_seq

import (
	"crypto/ed25519"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/freezeburn"
	"github.com/lunfardo314/proxima/ledger/multistate"
	ledgeroracle "github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/sequencer/oracle"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/lines"
	"github.com/lunfardo314/proxima/util/vrf"
)

type (
	// StemAggregates holds the past-cone-aware aggregates the sequencer task
	// (or the distribute path) plumbs into the produced StemLock. When the
	// caller does not provide them, buildStemLock falls back to a local-input-
	// only auto-compute (sufficient for single-tx past cones — distribute and
	// most simple tests).
	//
	// All values describe the NEW branch being built (i.e. they include this
	// transaction's contribution: its inflation, its consumed inputs, its tx).
	//
	// TotalSupply and TotalCoverage are NOT carried here — the txbuilder always
	// derives them from the predecessor stem using the on-chain recurrence
	// (totalSupply = predSupply + slotInflation; totalCoverage = (predCov >> K)
	// + coverageDelta). This guarantees the produced stem satisfies the
	// stemLock constraint regardless of which off-chain coverage estimator the
	// caller used to compute its own coverage view.
	StemAggregates struct {
		// CoverageDelta / FrozenCoverageDelta / SlotInflation describe the past
		// cone EXCLUDING this branch transaction itself. buildStemLock adds the
		// branch's own chain+branch inflation to SlotInflation, +1 to
		// NumConfirmedTransactions, and the branch's own frozen-coverage change
		// to the accumulated FrozenCoverage before populating the produced
		// StemLock — this matches what the milestone attacher will compute when
		// validating the branch (which DOES include the branch tx in its past
		// cone).
		CoverageDelta uint64
		// FrozenCoverageDelta is the signed change in total frozen-by-delegation
		// tokens over the past cone EXCLUDING this branch tx; BaselineFrozenCoverage
		// is the accumulated total on the baseline branch. buildStemLock folds in
		// the branch tx's own change and emits FrozenCoverage = baseline + delta.
		FrozenCoverageDelta      int64
		BaselineFrozenCoverage   uint64
		SlotInflation            uint64
		NumConfirmedTransactions uint32
		// NumSeqTransactions is the past-cone new sequencer-tx count EXCLUDING
		// this branch tx; buildStemLock adds +1 (the branch tx is itself a
		// sequencer tx, always new). NumSeq is the FINAL distinct-sequencer count
		// already INCLUDING this branch's own sequencer (the caller seeds its own
		// sequencer ID before counting, matching the verifying attacher whose
		// cone contains the branch tx); buildStemLock uses it verbatim. These
		// land in the DAGDeltaData tuple, NOT StemLock.
		NumSeqTransactions uint32
		NumSeq             uint32
		// 24-byte trie root of the predecessor branch (per metadata-refactor §3).
		// Empty / nil leaves Source() emitting 24 zero bytes (genesis convention).
		BaselineRoot []byte
		// OracleCommitment is the commitment to the oracle data of the past cone, nil when it is
		// empty; the builder always writes it as element 5 of DAGDeltaData (kb/oracle_data.md).
		OracleCommitment []byte
		// OracleUncommitted leaves element 5 out, as a builder of an earlier release does; for tests
		OracleUncommitted bool
	}

	SeqTxBuilder struct {
		*txbuildercore.TxBuilder
		// Typed mirrors of consumed / produced outputs — bytes live in
		// the embedded core builder; these slices let sequencer code
		// inspect amounts, locks and chain constraints without
		// re-parsing each output.
		ConsumedOutputs []*ledger.Output
		ProducedOutputs []*ledger.Output
		*ledger.Library // cached library for this transaction's slot
		origSeqData     *seqdata.SequencerData
		rdr             multistate.IndexedStateReader
		nextSeqData     *seqdata.SequencerData
		signatureType   byte
		privateKey      []byte
		vrfPrivateKey   []byte
		publicKey       []byte
		chainInput      *ledger.OutputWithChainID
		stemInput       *ledger.OutputWithID // it is branch tx if != nil
		// chainEpochSlots / chainMaxFrozenEpochs are this sequencer chain's
		// own immutable delegation params, carried as the two args of the
		// sequencer constraint at slot 4. Read once in New() and asserted
		// non-zero (every sequencer chain has the constraint, locked at
		// origin).
		chainEpochSlots                uint32
		chainMaxFrozenEpochs           byte
		doNotInflateMainChain          bool    // default is inflate
		chainOutAmounts                []int64 // allocated in New(): AmountIndexFrozenCoverage + chainMaxFrozenEpochs
		vrfProof                       []byte
		coverageContributionUpperBound uint64 // upper bound for coverage contribution, 0 means no enforcement
		enforceFreezeUpperBound        bool   // if true, check upper bound before each delegation freeze
		// oracleDeclarationSkipped is the size the sequencer output would have had with its oracle
		// declaration, when the declaration was left out for exceeding the output size limit
		oracleDeclarationSkipped int
		// oracleConfig is the node config for oracle values; nil when this builder declares none
		oracleConfig   *oracle.NodeConfig
		stemAggregates *StemAggregates // override for buildStemLock; nil → auto-compute
		baselineRoot   []byte          // optional caller-supplied predecessor branch trie root
		// freezeEpochPicker places a freeze made outside the freeze pass (a
		// top-up on an unfrozen delegation) into the epoch the pass would
		// choose, so both spread the load the same way. nil → the longest freeze.
		freezeEpochPicker func(amount uint64) (untilEpoch uint32, ok bool)
		// coverageDelta is the per-milestone ledger coverage delta written onto
		// the sequencer constraint of EVERY milestone (branch and non-branch).
		// Set explicitly via SetCoverageDelta (production proposer path). nil →
		// single-tx-past-cone auto-compute (sum of consumed outputs) for
		// distribute / simple tests. See resolveCoverageDelta.
		coverageDelta *uint64
		// coverageBatchCredit is the frozen coverage the delegations still to be frozen in this
		// milestone will add (SetCoverageBatch): from library upgrade 7 the ledger judges every fresh
		// freeze against the sequencer's coverage after the whole milestone, so a sequencer that
		// qualifies by coverage alone admits its freezes as a batch. coverageAdmitted is set once a
		// freeze relied on it; the milestone is then checked whole before it is built.
		coverageBatchCredit uint64
		coverageAdmitted    bool
	}

	TxBuilderCommand interface {
		// Apply valid=false means it is permanently invalid, err is a reason why not possible to apply it
		Apply(txb *SeqTxBuilder) (valid bool, err error)
		Lines(prefix ...string) *lines.Lines
		// AttachmentCostDelta returns the total attachment cost contribution of this command,
		// including the base tag-along input (+1) plus any additional inputs/outputs the command creates.
		// This value is added to seqTxCost to predict the final sequencer transaction cost.
		AttachmentCostDelta() int
	}
	Params struct {
		Timestamp             base.LedgerTime
		Predecessor           *ledger.OutputWithChainID
		Stem                  *ledger.OutputWithID
		SignatureType         byte
		PrivateKey            []byte
		PublicKey             []byte
		StateReader           multistate.IndexedStateReader
		DoNotInflateMainChain bool
		// VRFPrivateKey, for tests only, proves a branch's VRF instead of the signing key. The VRF
		// key the output carries is never taken from it (NextSeqVRFKey): the ledger sets it only to
		// the signer's key.
		VRFPrivateKey []byte
		// OracleConfig is what the node config says about oracle values, applied where the sequencer
		// data says nothing (kb/oracle_data.md). nil: the transaction declares no oracle data.
		OracleConfig *oracle.NodeConfig
	}
)

// New initializes sequencer tx builder and performs necessary validity check
func New(par Params) (*SeqTxBuilder, error) {

	ret := &SeqTxBuilder{
		Library:               ledger.L(par.Timestamp.Slot), // cached library for this transaction's slot
		signatureType:         par.SignatureType,
		oracleConfig:          par.OracleConfig,
		privateKey:            par.PrivateKey,
		publicKey:             par.PublicKey,
		chainInput:            par.Predecessor,
		stemInput:             par.Stem,
		TxBuilder:             txbuildercore.New(0),
		ConsumedOutputs:       make([]*ledger.Output, 0),
		ProducedOutputs:       make([]*ledger.Output, 0),
		rdr:                   par.StateReader,
		doNotInflateMainChain: par.DoNotInflateMainChain,
		vrfPrivateKey:         par.VRFPrivateKey,
	}
	// Read this sequencer chain's immutable delegation params from the
	// sequencer constraint at slot 4. The constraint is mandatory on
	// every sequencer chain (locked at origin) — its absence is a
	// programming error: SeqTxBuilder must not be invoked on a regular
	// chain.
	seqBytes, err := par.Predecessor.Output.At(int(ledger.SequencerConstraintFixedIndex))
	if err != nil || len(seqBytes) == 0 {
		return nil, fmt.Errorf("SeqTxBuilder: predecessor chain output %s is not a sequencer chain (no sequencer constraint at slot %d)",
			par.Predecessor.ID.StringShort(), ledger.SequencerConstraintFixedIndex)
	}
	if _, err = ledger.SequencerConstraintFromBytesWithLib(seqBytes, ret.Library); err != nil {
		return nil, fmt.Errorf("SeqTxBuilder: invalid sequencer constraint on predecessor chain output: %w", err)
	}
	ret.chainEpochSlots = ret.Library.DelegationEpochSlots
	ret.chainMaxFrozenEpochs = byte(ret.Library.DelegationMaxFrozenEpochs)
	// Sized once: token balance + inflation + per-epoch frozen-coverage
	// slots. chainMaxFrozenEpochs is fixed for a chain's lifetime so a
	// single allocation per builder suffices.
	ret.chainOutAmounts = make([]int64, int(ledger.AmountIndexFrozenCoverage)+int(ret.chainMaxFrozenEpochs))

	sd, err := ledger.ParseSequencerData(par.Predecessor.Output)
	if err != nil {
		ret.origSeqData = seqdata.New()
	} else {
		ret.origSeqData = &sd
	}
	ret.nextSeqData = ret.origSeqData.Clone()
	// A branch's chain-predecessor input is pace-exempt: the ledger (scanInputs) requires
	// strict monotonicity only. That exemption is what lets the final pre-branch consolidation
	// land at the last tick of the slot with the branch one tick later, so neither the ledger
	// pace constant nor the sequencer's own cadence may be applied to it.
	diffTicksChain := base.DiffTicks(par.Timestamp, par.Predecessor.Timestamp())
	if par.Timestamp.IsSlotBoundary() {
		if diffTicksChain < 1 {
			return nil, fmt.Errorf("SeqTxBuilder: branch chain-predecessor is not strictly monotonic: %s", par.Timestamp.String())
		}
	} else if diffTicksChain < int64(ret.TransactionPaceSequencer) ||
		diffTicksChain < int64(ret.origSeqData.Pace()) {
		return nil, fmt.Errorf("SeqTxBuilder: pace constraint violated: %s", par.Timestamp.String())
	}

	ret.SetTimestamp(par.Timestamp)

	if ret.IsSlotBoundary() {
		if par.Stem == nil {
			return nil, fmt.Errorf("SeqTxBuilder: wrong timestamp or stem for branch transaction: %s", par.Timestamp.String())
		}
	}

	if ret.stemInput != nil {
		// calculate VRF proof for the branch
		prevStem, ok := ret.stemInput.Output.StemLock()
		util.Assertf(ok, "SequencerTxBuilderinconsistency: cannot find previous stem")

		// ECVRF (RFC 9381) proof over the branch's VRF message, as the library of
		// the branch's slot defines it.
		msg := ret.Library.BranchVRFMessage(prevStem.VRFProof, ret.TxData.Timestamp.Slot)
		// proved with the signing key: the sequencer tries a branch only when the chain's VRF key is
		// its own (eligibleForSlot)
		vrfKey := ret.vrfPrivateKey
		if vrfKey == nil {
			vrfKey = ret.privateKey
		}
		proof, err := vrf.Prove(vrfKey, msg)
		util.AssertNoError(err)
		ret.vrfProof = proof
	}

	// form initial amounts vector

	if !ret.doNotInflateMainChain {
		// calculate main chain inflation amount
		if ret.IsSlotBoundary() {
			if ret.Library.HasUpgrade9() {
				// one slot of chain inflation on the predecessor plus the fixed bonus, never the
				// bonus instead of it (invariant D10)
				ret.chainOutAmounts[ledger.AmountIndexInflation] = int64(ret.Library.ChainInflationOneSlot(
					ret.chainInput.Output.TokenBalance()+uint64(ret.chainInput.Output.FrozenCoverage(0)),
					ret.chainInput.Timestamp().Slot,
				) + ledger.BranchBonus)
			} else if ret.Library.HasUpgrade7() {
				// the bonus the chain predecessor committed to: its own sequencer data's
				ret.chainOutAmounts[ledger.AmountIndexInflation] = int64(ret.origSeqData.BranchBonus())
			} else {
				// from VRF proof for branch
				util.Assertf(len(ret.vrfProof) > 0, "len(vrfProof)>0")
				ret.chainOutAmounts[ledger.AmountIndexInflation] = int64(ret.Library.BranchInflationBonus(ret.vrfProof, par.Timestamp.Slot))
			}
		} else {
			// for non-branch
			if ret.chainInput.Timestamp().Slot != ret.TxData.Timestamp.Slot {
				ret.chainOutAmounts[ledger.AmountIndexInflation] = int64(ret.Library.ChainInflationOneSlot(
					ret.chainInput.Output.TokenBalance()+uint64(ret.chainInput.Output.FrozenCoverage(0)),
					ret.chainInput.Timestamp().Slot,
				))
			}
		}
	}
	predAmounts := par.Predecessor.Output.Amounts()
	ret.chainOutAmounts[ledger.AmountIndexTokenBalance] = int64(predAmounts.TokenBalance()) + ret.chainOutAmounts[ledger.AmountIndexInflation]

	// Frozen coverage at the predecessor adjusted to the epoch of the
	// successor. Uses this chain's own immutable delegation params from
	// the sequencer constraint.
	diffEpochsInt := ret.DiffEpochs(par.Predecessor.ChainID, par.Timestamp, par.Predecessor.Timestamp(), ret.chainEpochSlots)
	util.Assertf(diffEpochsInt >= 0, "diffEpochsInt>=0")
	diffEpochs := uint32(diffEpochsInt)

	maxFrozenEpochs := uint32(ret.chainMaxFrozenEpochs)
	predecessorFrozenCoverageAdjusted := func(i uint32) (result int64) {
		if idx := i + diffEpochs; idx < maxFrozenEpochs {
			result = predAmounts.FrozenCoverageAt(byte(idx))
		}
		return
	}
	for i := uint32(0); i < maxFrozenEpochs; i++ {
		ret.chainOutAmounts[ledger.AmountIndexFrozenCoverage+byte(i)] = predecessorFrozenCoverageAdjusted(i)
	}

	// initialize coverage-contribution bounds for delegation freeze checking
	if ret.stemInput != nil {
		ret.coverageContributionUpperBound = ret.Library.CoverageContributionUpperBound(par.Timestamp.Slot)
		ret.enforceFreezeUpperBound = ret.origSeqData.IsFreezeBoundsEnforced()
	}

	// consume chain and stem (optionally) outputs but do not unlock it
	idx, err := ret.ConsumeOutput(ret.chainInput.Output, ret.chainInput.ID)
	util.AssertNoError(err)
	util.Assertf(idx == 0, "idx==0")

	if par.Stem != nil {
		idx, err = ret.ConsumeOutput(ret.stemInput.Output, ret.stemInput.ID)
		util.AssertNoError(err)
		util.Assertf(idx == 1, "idx==1")
	}
	return ret, nil
}

func NewWithSequencerID(ts base.LedgerTime,
	seqID base.ChainID,
	privateKey ed25519.PrivateKey,
	rdr multistate.SugaredStateReader) (*SeqTxBuilder, error) {

	seqIn, err := rdr.GetChainOutputWithChainID(seqID)
	if err != nil {
		return nil, fmt.Errorf("error while retrieving chain origin for %s: %w", seqID.String(), err)
	}
	var stemIn *ledger.OutputWithID
	if ts.IsSlotBoundary() {
		stemIn = rdr.GetStemOutput()
	}
	return New(Params{
		Timestamp:     ts,
		Predecessor:   &seqIn,
		Stem:          stemIn,
		SignatureType: base.SignatureTypeED25519,
		PrivateKey:    privateKey,
		PublicKey:     privateKey.Public().(ed25519.PublicKey),
		StateReader:   rdr,
	})
}

// BranchInflationAmount returns the branch inflation bonus this txbuilder
// will apply to its sequencer chain output (set at New time from VRF proof).
// Valid only on branch txs (StemInput != nil); 0 otherwise.
func (txb *SeqTxBuilder) BranchInflationAmount() uint64 {
	if txb.stemInput == nil {
		return 0
	}
	return uint64(txb.chainOutAmounts[ledger.AmountIndexInflation])
}

// StemInput is the stem the branch consumes, the parent's; nil on a non-branch.
func (txb *SeqTxBuilder) StemInput() *ledger.OutputWithID {
	return txb.stemInput
}

// VRFProof is the VRF proof of the branch this txbuilder builds, nil on a non-branch.
func (txb *SeqTxBuilder) VRFProof() []byte {
	return txb.vrfProof
}

// ChangesVRFKey tells whether the sequencer output this builder makes moves the chain's VRF key to the
// signer's: a branch doing so records lottery capital 0 (library upgrade 9).
func (txb *SeqTxBuilder) ChangesVRFKey() bool {
	upgradeSlot, _ := txb.Library.Upgrade9Activation()
	vrfKey := ledger.NextSeqVRFKey(txb.chainInput, txb.publicKey, txb.TxData.Timestamp.Slot, upgradeSlot)
	return ledger.IsSeqVRFKeyChange(txb.chainInput, vrfKey, upgradeSlot)
}

func (txb *SeqTxBuilder) ChainInput() *ledger.OutputWithChainID {
	return txb.chainInput
}

// ChainDelegationParams returns the (epochSlots, maxFrozenEpochs) values
// inlined into this sequencer chain's sequencer constraint at origin.
// Both are guaranteed non-zero (constraint is mandatory on every
// sequencer chain and bounds-checked in EasyFL: epochSlots ∈ [500,
// 2000], maxFrozenEpochs ∈ [8, 35]).
func (txb *SeqTxBuilder) ChainDelegationParams() (epochSlots uint32, maxFrozenEpochs byte) {
	return txb.chainEpochSlots, txb.chainMaxFrozenEpochs
}

// SetFreezeEpochPicker installs the epoch placement of the proposal's freeze
// pass for freezes made by requests.
func (txb *SeqTxBuilder) SetFreezeEpochPicker(pick func(amount uint64) (uint32, bool)) {
	txb.freezeEpochPicker = pick
}

// pickFreezeEpoch is the last epoch a fresh freeze of amount runs to: the
// placement's choice when one is installed, else the longest freeze.
func (txb *SeqTxBuilder) pickFreezeEpoch(amount uint64) (uint32, bool) {
	if txb.freezeEpochPicker != nil {
		return txb.freezeEpochPicker(amount)
	}
	txEpoch := txb.EpochFromSlotDirect(txb.chainInput.ChainID, txb.TxData.Timestamp.Slot, txb.chainEpochSlots)
	return txEpoch + uint32(txb.chainMaxFrozenEpochs) - 1, true
}

// IsConsumed reports whether the output is already an input of this transaction.
func (txb *SeqTxBuilder) IsConsumed(oid base.OutputID) bool {
	for _, id := range txb.TxData.InputIDs {
		if *id == oid {
			return true
		}
	}
	return false
}

func (txb *SeqTxBuilder) IsSlotBoundary() bool {
	return txb.TxData.Timestamp.IsSlotBoundary()
}

func (txb *SeqTxBuilder) SetInflateMainChain(inflate bool) {
	txb.doNotInflateMainChain = !inflate
}

func (txb *SeqTxBuilder) AddEndorsement(txid base.TransactionID) error {
	txb.TxData.Endorsements = append(txb.TxData.Endorsements, txid)
	if len(txb.TxData.Endorsements) > int(txb.MaxNumberOfEndorsements) {
		return fmt.Errorf("SeqTxBuilder: too many endorsements")
	}
	return nil
}

// AddSimpleInput output must have 2 constraints and lock must be address25519 or chainLock
func (txb *SeqTxBuilder) AddSimpleInput(o ledger.OutputWithID) error {
	idx, err := txb.ConsumeOutput(o.Output, o.ID)
	if err != nil {
		return fmt.Errorf("AddSimpleInput: %v", err)
	}
	txb.chainOutAmounts[ledger.AmountIndexTokenBalance] += int64(o.Output.TokenBalance())
	switch o.Output.Lock().Name() {
	case ledger.SigLockName:
		if err = txb.PutUnlockReference(idx, ledger.ConstraintIndexLock, 0); err != nil {
			return fmt.Errorf("AddSimpleInput: %v", err)
		}
	case ledger.ChainLockName:
		txb.PutUnlockParams(idx, ledger.ConstraintIndexLock, ledger.NewChainLockUnlockParams(0))
	default:
		return fmt.Errorf("AddSimpleInput: wrong ock type")
	}
	return nil
}

// AddTagAlongInput returns:
//
//	-- false, error if output is permanently invalid. If err != nil, it is a reason why
//	-- true, error it is temporary cannot be applied
func (txb *SeqTxBuilder) AddTagAlongInput(o ledger.OutputWithID) (cmd TxBuilderCommand, valid bool, err error) {
	if cmd, valid, err = txb.TxBuilderCommandFromOutput(o); err == nil {
		valid, err = cmd.Apply(txb)
	}
	if err != nil {
		err = fmt.Errorf("AddTagAlongInput: %w", err)
	}
	return
}

// advanceShare is the promille of the projected inflation this sequencer is
// prepared to advance: exactly what the delegator demanded when greedy,
// otherwise everything above the sequencer's own profit margin. The absolute
// advance is derived from it by DelegationOutput.AdvanceForShare, so builder
// and constraint round identically, and the share itself is pinned onto the
// successor for the early-stop unwind to read.
func (txb *SeqTxBuilder) advanceShare(delegationIn *ledger.DelegationOutput) (uint16, error) {
	delegatorRequirement := delegationIn.RequiredInflationCut
	seqTolerance := txb.MaxDelegatorCut()
	if seqTolerance < delegatorRequirement {
		return 0, fmt.Errorf("SeqTxBuilder.FreezeDelegation: advance required by delegator is loss-making for the sequencer")
	}
	if txb.origSeqData.IsGreedy() {
		return delegatorRequirement, nil
	}
	return seqTolerance, nil
}

// MaxDelegatorCut is the largest share of the inflation, in promille, this sequencer
// leaves a delegator: everything above its own profit margin.
func (txb *SeqTxBuilder) MaxDelegatorCut() uint16 {
	return 1000 - txb.origSeqData.InflationProfitMarginPromille()
}

// ownBalanceReserve is the balance the ledger requires the sequencer output to keep when the
// milestone produces the frozen delegation output delegationOut: its storage deposit, measured on
// the predecessor's layout with the delegation's frozen coverage added, and the minimum own balance.
func (txb *SeqTxBuilder) ownBalanceReserve(delegationOut *ledger.Output) uint64 {
	projected := slices.Clone(txb.chainOutAmounts)
	for i, c := range delegationOut.Amounts().FrozenCoverageVector(txb.chainMaxFrozenEpochs) {
		projected[ledger.AmountIndexFrozenCoverage+byte(i)] += c
	}
	ret := txb.Library.MinimumStorageDeposit(txb.chainInput.Output.Clone(func(o *ledger.OutputBuilder) {
		o.PutAmounts(projected...)
	}))
	minOwnSrc := fmt.Sprintf("if(lessThan(uint8Bytes(u64/%d), uint8Bytes(constMinSequencerOriginBalanceSlot)), u64/0, _prox(constMinSequencerOriginBalanceProx))",
		txb.chainInput.Output.ChainConstraint().OriginSlot)
	if minOwn, errEval := txb.Library.EvalFromSource(nil, minOwnSrc); errEval == nil {
		ret = max(ret, binary.BigEndian.Uint64(minOwn))
	}
	return ret
}

// FreezeDelegation makes delegated output frozen, until freezeUntilEpoch or the longest span the sequencer
// can pay the advance for, whichever ends first. Returned valid = false if output is permanently invalid and freezing should not be repeated again
func (txb *SeqTxBuilder) FreezeDelegation(delegationIn *ledger.DelegationOutput, freezeUntilEpoch ...uint32) (successorIdx byte, valid bool, err error) {
	if !delegationIn.IsUnlockableByTargetForFreezing(txb.TxData.Timestamp.Slot) {
		valid = true
		err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: output cannot be unlocked by the target for freezing:\n%s", delegationIn.LinesHRFull("   ").String())
		return
	}
	if len(txb.ConsumedOutputs) > 255 {
		valid = true
		err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: too many inputs")
		return
	}
	if len(txb.ProducedOutputs) > 254 {
		valid = true
		err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: too many produced outputs")
		return
	}
	if delegationIn.Target != txb.chainInput.ChainID {
		err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: cannot be unlocked by the sequencer at %s", txb.TxData.Timestamp.String())
		return
	}
	txEpoch := txb.EpochFromSlotDirect(delegationIn.Target, txb.TxData.Timestamp.Slot, delegationIn.EpochSlots())

	freezeMaxEpoch := delegationIn.FreezeUntilMax(txb.TxData.Timestamp)
	var lastEpochToFreeze uint32
	if len(freezeUntilEpoch) > 0 && freezeUntilEpoch[0] <= freezeMaxEpoch && freezeUntilEpoch[0] >= txEpoch {
		lastEpochToFreeze = freezeUntilEpoch[0]
	} else {
		lastEpochToFreeze = freezeMaxEpoch
	}
	util.Assertf(lastEpochToFreeze >= txEpoch, "lastEpochToFreeze>=txEpoch")

	frozenEpochs := lastEpochToFreeze - txEpoch + 1
	var share uint16
	if share, err = txb.advanceShare(delegationIn); err != nil {
		return
	}
	predIdx := byte(len(txb.ConsumedOutputs))
	delegationOut, err := delegationIn.MakeDelegationFreezeOutput(txb.TxData.Timestamp, lastEpochToFreeze, predIdx, share)
	if err != nil {
		err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: %w", err)
		return
	}
	// A sequencer short of the advance for the whole span freezes for the longest span it can pay
	// rather than not at all: losing the frozen coverage can take it under the branching floor. It can
	// pay what leaves its chain output the balance the ledger requires of it, or the milestone would
	// fail instead of the freeze. That is the storage deposit, measured on the predecessor's layout
	// with this freeze's frozen coverage over the whole span added (the most any span of it can grow
	// the output by), and, for a chain started from library upgrade 6 on, the minimum own balance of
	// every sequencer output (a library without that bound fails the evaluation).
	reserve := txb.ownBalanceReserve(delegationOut)
	available := txb.chainOutAmounts[ledger.AmountIndexTokenBalance] - int64(reserve)
	affordable := func(epochs uint32) bool {
		return available >= int64(delegationIn.AdvanceForShare(txb.TxData.Timestamp, epochs, share))
	}
	if !affordable(1) {
		// even the current epoch alone is unaffordable: considered permanently invalid (even if not true 100%)
		valid = false
		err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: not enough token balance for the advance of one epoch (%s available above the balance the sequencer output must keep)",
			util.Th(available))
		return
	}
	if !affordable(frozenEpochs) {
		// the advance grows with the span: bisect for the longest affordable one
		lo, hi := uint32(1), frozenEpochs
		for hi-lo > 1 {
			if mid := (lo + hi) / 2; affordable(mid) {
				lo = mid
			} else {
				hi = mid
			}
		}
		frozenEpochs = lo
		lastEpochToFreeze = txEpoch + lo - 1
		if delegationOut, err = delegationIn.MakeDelegationFreezeOutput(txb.TxData.Timestamp, lastEpochToFreeze, predIdx, share); err != nil {
			err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: %w", err)
			return
		}
	}
	advance := delegationIn.AdvanceForShare(txb.TxData.Timestamp, frozenEpochs, share)

	projectedTokenBalance := txb.chainOutAmounts[ledger.AmountIndexTokenBalance] - int64(advance)
	projectedFrozen0 := txb.chainOutAmounts[ledger.AmountIndexFrozenCoverage] +
		delegationOut.Amounts().FrozenCoverageAt(0)
	projectedCoverage := uint64(projectedTokenBalance + projectedFrozen0)

	// a fresh freeze needs the own-capital bound at the start of the transaction or, from library
	// upgrade 7, the coverage bound after the whole transaction, as the ledger checks it: the
	// delegation being frozen counted, and the rest of the milestone's batch of freezes
	own := txb.chainInput.Output.TokenBalance()
	credit := uint64(delegationOut.Amounts().FrozenCoverageAt(0))
	if !txb.Library.QualifiesForBranch(own, projectedCoverage) {
		rest := txb.coverageBatchCredit - min(credit, txb.coverageBatchCredit)
		if !txb.Library.QualifiesForBranch(own, projectedCoverage+rest) {
			valid = true
			err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: skipping, under both bounds of a fresh freeze (own %s, coverage %s with the batch)",
				util.Th(own), util.Th(projectedCoverage+rest))
			return
		}
		txb.coverageAdmitted = true
	}
	txb.coverageBatchCredit -= min(credit, txb.coverageBatchCredit)

	// check if freezing this delegation would push coverage above the upper bound
	if txb.enforceFreezeUpperBound {
		if projectedCoverage > txb.coverageContributionUpperBound {
			valid = true
			err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: skipping, would exceed coverage contribution upper bound (%s > %s)",
				util.Th(projectedCoverage), util.Th(txb.coverageContributionUpperBound))
			return
		}
	}

	if err = txb.checkMaxFrozen(delegationOut.Amounts().FrozenCoverageAt(0)); err != nil {
		valid = true
		err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: skipping, %w", err)
		return
	}

	// A failed freeze must leave the builder unchanged: the attacher can roll
	// back its past cone, but not an input already consumed by this builder.
	if err = delegationOut.EnoughAmountForStorageDeposit(); err != nil {
		err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: %w", err)
		return
	}

	idx, err := txb.ConsumeOutput(delegationIn.Output, delegationIn.ID)
	if err != nil {
		err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: %w", err)
		return
	}
	util.Assertf(idx == predIdx, "idx == predIdx")

	successorIdx, err = txb.ProduceOutput(delegationOut)
	if err != nil {
		err = fmt.Errorf("SeqTxBuilder.FreezeDelegation: %w", err)
		return
	}
	txb.chainOutAmounts[ledger.AmountIndexTokenBalance] -= int64(advance)
	// unlock delegation lock as target. First byte is chain lock unlock, 2nd byte indicates it is target unlock
	txb.PutUnlockParams(idx, ledger.ConstraintIndexLock, ledger.NewChainLockUnlockParams(0), ledger.DelegationUnlockedByTarget)
	// unlock chain
	txb.PutUnlockParams(idx, ledger.ConstraintIndexChain, ledger.NewChainUnlockParams(successorIdx))

	// add frozen coverage to the sequencer output. Vector size is this
	// chain's chainMaxFrozenEpochs — the delegation targets this chain
	// so its TargetMaxFrozenEpochs equals our chainMaxFrozenEpochs.
	a := delegationOut.Amounts().FrozenCoverageVector(txb.chainMaxFrozenEpochs)
	for i, c := range a {
		txb.chainOutAmounts[ledger.AmountIndexFrozenCoverage+byte(i)] += c
	}
	valid = true
	return
}

// checkMaxFrozen refuses a freeze or a top-up that would take the sequencer's
// frozen coverage, cell 0 of its vector, above the max_frozen bound in its data.
// added is what the transition adds to cell 0.
func (txb *SeqTxBuilder) checkMaxFrozen(added int64) error {
	bound, limited := txb.origSeqData.MaxFrozenCoverage()
	if !limited {
		return nil
	}
	projected := txb.chainOutAmounts[ledger.AmountIndexFrozenCoverage] + added
	if projected > 0 && uint64(projected) > bound {
		return fmt.Errorf("frozen coverage would exceed the max_frozen bound (%s > %s)", util.Th(projected), util.Th(bound))
	}
	return nil
}

// FreezesNothing is true when either of the sequencer's freeze caps,
// max_frozen or max_frozen_delegations, is 0.
func (txb *SeqTxBuilder) FreezesNothing() bool {
	return txb.origSeqData.FreezesNothing()
}

// ErrCoverageBatchShort: fresh freezes were admitted on the coverage of the milestone's batch, and
// the freezes actually made leave the sequencer under both bounds.
var ErrCoverageBatchShort = errors.New("fresh freezes admitted on the batch's coverage, which the milestone falls short of")

// SetCoverageBatch declares the frozen coverage the delegations to be frozen in this milestone will
// add, for a sequencer that qualifies for fresh freezes by coverage alone (library upgrade 7).
func (txb *SeqTxBuilder) SetCoverageBatch(credit uint64) {
	txb.coverageBatchCredit = credit
}

// BelowMinSequencerBalance is true when the chain input holds less than the ledger's
// minimum sequencer balance and the library has no other path to a fresh freeze; a top-up
// of a delegation already frozen stays allowed. From library upgrade 7 a freeze qualifies by
// coverage too, decided per delegation in FreezeDelegation.
func (txb *SeqTxBuilder) BelowMinSequencerBalance() bool {
	return txb.Library.MinSequencerCoverage == 0 && txb.chainInput.Output.TokenBalance() < txb.Library.MinSequencerBalance
}

// MaxFrozenDelegationsPerEpoch is the sequencer's per-epoch freeze cap, read
// off its own data so that delegators see the same cap the sequencer applies.
func (txb *SeqTxBuilder) MaxFrozenDelegationsPerEpoch() uint32 {
	return txb.origSeqData.MaxFrozenDelegationsPerEpoch()
}

func (txb *SeqTxBuilder) AddWithdrawOutput(o *ledger.Output) error {
	// Withdrawal output must carry no inflation and no frozen coverage.
	// IsFrozenCoverageZero(N) reads positions [2 .. 2+N-1]; reading past
	// NumElements returns 0 from Amount(), so passing the chain's
	// chainMaxFrozenEpochs covers every position that could legitimately
	// hold a non-zero FC cell on this chain.
	if o.Inflation() != 0 || !o.Amounts().IsFrozenCoverageZero() {
		return fmt.Errorf("AddWithdrawOutput: only token balance can be non-zero")
	}
	amount := o.TokenBalance()
	if txb.chainOutAmounts[ledger.AmountIndexTokenBalance] < int64(amount) {
		return fmt.Errorf("AddWithdrawOutput: not enough token balance")
	}
	if _, err := txb.ProduceOutput(o); err != nil {
		return fmt.Errorf("AddWithdrawOutput: %w", err)
	}
	txb.chainOutAmounts[ledger.AmountIndexTokenBalance] -= int64(o.TokenBalance())
	return nil
}

func (txb *SeqTxBuilder) buildSequencerAndStemOutputs() error {
	// freezes admitted on the batch's coverage need it all: a planned freeze skipped for another
	// reason leaves the milestone short, and the ledger would refuse it
	if txb.coverageAdmitted {
		final := uint64(txb.chainOutAmounts[ledger.AmountIndexTokenBalance] + txb.chainOutAmounts[ledger.AmountIndexFrozenCoverage])
		if !txb.Library.QualifiesForBranch(txb.chainInput.Output.TokenBalance(), final) {
			return fmt.Errorf("%w: coverage %s after the milestone", ErrCoverageBatchShort, util.Th(final))
		}
	}
	// sequencer input
	txb.PutSignatureUnlock(0)

	// sequencer produced output, with the oracle declaration unless it would take the output over the
	// size limit: then the milestone carries none and the sequencer warns (OracleDeclarationSkipped)
	declaration := txb.oracleDeclaration()
	chainOut := txb.sequencerOutput(declaration)
	if declaration != nil && len(chainOut.Bytes()) > transaction.MaxOutputSize {
		txb.oracleDeclarationSkipped = len(chainOut.Bytes())
		chainOut = txb.sequencerOutput(nil)
	}
	chainOutIdx, err := txb.ProduceOutput(chainOut)
	if err != nil {
		return fmt.Errorf("SeqTxBuilder: %w", err)
	}

	// unlock sequencer chain constraint
	txb.PutUnlockParams(0, ledger.ConstraintIndexChain, ledger.NewChainUnlockParams(chainOutIdx))
	return txb.buildStemOutput(chainOutIdx)
}

// oracleDeclaration is the oracle declaration of this milestone (kb/oracle_data.md), nil for none.
// A sequencer declares once per slot: in the first non-branch milestone of its chain line in the slot,
// the one whose chain predecessor is in an earlier slot or is the slot's branch. A milestone continuing
// from an earlier output after a lost one meets the same condition, so it declares again.
func (txb *SeqTxBuilder) oracleDeclaration() []byte {
	if txb.oracleConfig == nil || txb.stemInput != nil || txb.chainInput == nil {
		return nil // branches declare nothing
	}
	slot := txb.TxData.Timestamp.Slot
	if pred := txb.chainInput.ID; pred.Slot() == slot && !pred.IsBranchTransaction() {
		return nil
	}
	cfg := &oracle.Config{Node: txb.oracleConfig, SeqData: txb.nextSeqData, Slot: slot}
	var pairs []ledgeroracle.Pair
	for _, k := range cfg.Keys() {
		if v := oracle.GetOracleValue(k, cfg); v != nil {
			pairs = append(pairs, ledgeroracle.Pair{Key: []byte(k), Value: v})
		}
	}
	return ledgeroracle.EncodeDeclaration(pairs)
}

// OracleDeclarationSkipped is the size the sequencer output would have had with its oracle
// declaration, when that was over the output size limit and the declaration was left out; 0 otherwise.
func (txb *SeqTxBuilder) OracleDeclarationSkipped() int {
	return txb.oracleDeclarationSkipped
}

// sequencerOutput builds the produced sequencer output, carrying the oracle declaration given.
func (txb *SeqTxBuilder) sequencerOutput(declaration []byte) *ledger.Output {
	return ledger.NewOutput(func(o *ledger.OutputBuilder) {
		o.PutAmounts(txb.chainOutAmounts[:]...)
		o.PutLock(txb.chainInput.Output.Lock())

		// chain constraint at fixed index 2
		// compute cumulative inflation values for the chain constraint
		totalInflation := uint64(txb.chainOutAmounts[ledger.AmountIndexInflation])
		var chainInflation, branchBonus uint64
		if txb.stemInput != nil && txb.Library.HasUpgrade9() {
			// branch transaction from upgrade 9: chain inflation plus the fixed bonus
			branchBonus = ledger.BranchBonus
			chainInflation = totalInflation - branchBonus
		} else if txb.stemInput != nil {
			// branch transaction before upgrade 9: all inflation is branch bonus
			branchBonus = totalInflation
		} else {
			// non-branch transaction: all inflation is chain inflation
			chainInflation = totalInflation
		}
		var branchCounterInc uint32
		if txb.stemInput != nil {
			branchCounterInc = 1
		}
		chainOutConstraint := ledger.NewChainConstraint(
			txb.chainInput.ChainID, 0, txb.chainInput.OriginSlot,
			txb.chainInput.CumulativeChainInflation+chainInflation,
			txb.chainInput.CumulativeBranchBonus+branchBonus,
			txb.chainInput.TransitionCounter+1,
			txb.chainInput.BranchCounter+branchCounterInc,
		)
		o.PutConstraint(chainOutConstraint.Bytes(), ledger.ConstraintIndexChain)
		// Sequencer constraint: epochSlots/maxFrozenEpochs are the immutable
		// delegation params (re-emitted from the predecessor); coverageDelta is
		// this milestone's per-cone coverage delta (mutable, constrained
		// strictly increasing within a slot — see def/sequencer.easyfl).
		sequencerConstraint := ledger.NewSequencerConstraint(txb.resolveCoverageDelta())
		idxSeq := o.MustPushConstraint(sequencerConstraint.Bytes())
		util.Assertf(idxSeq == ledger.SequencerConstraintFixedIndex, "idxSeq == SequencerConstraintFixedIndex")
		idxMsData := o.MustPushConstraint(easyfl.InlineDataBytecode(txb.nextSeqData.Bytes()))
		util.Assertf(idxMsData == ledger.SeqMilestoneDataFixedIndex, "idxMsData == SeqMilestoneDataFixedIndex")
		// the extension element. Before library upgrade 9, element 0 commits to the bonus of this
		// output's own sequencer data, which the next branch reveals; from it, element 0 is empty, or
		// the lottery capital on a branch. The capital fields of upgrade 9 follow, written before the
		// upgrade too (unchecked), so the builder needs no switch for them. Element 3, the VRF key,
		// moves to the signer's key wherever the ledger allows (NextSeqVRFKey), so after a controller
		// change the chain proves under its new key from the next first slot of a period.
		upgradeSlot, _ := txb.Library.Upgrade9Activation()
		slot := txb.TxData.Timestamp.Slot
		selfWeight := uint64(max(txb.chainOutAmounts[ledger.AmountIndexTokenBalance]+txb.chainOutAmounts[ledger.AmountIndexFrozenCoverage], 0))
		vrfKey := ledger.NextSeqVRFKey(txb.chainInput, txb.publicKey, slot, upgradeSlot)
		keyChange := txb.ChangesVRFKey()
		capital := ledger.NextSeqCapitalFields(txb.chainInput, slot, selfWeight, keyChange, upgradeSlot)
		var elem0 []byte
		switch {
		case !txb.Library.HasUpgrade9():
			elem0 = ledger.BidCommitment(txb.nextSeqData.BranchBonus(), bidSalt(txb.privateKey, slot))
		case txb.stemInput != nil && keyChange:
			elem0 = ledger.LotteryCapitalBytes(0)
		case txb.stemInput != nil:
			elem0 = ledger.LotteryCapitalBytes(ledger.NextLotteryCapital(txb.chainInput, slot, upgradeSlot))
		}
		idxExt := o.MustPushConstraint(ledger.SeqExtensionWithCapitalBytecode(elem0, capital, vrfKey, declaration))
		util.Assertf(idxExt == ledger.SeqExtensionFixedIndex, "idxExt == SeqExtensionFixedIndex")
	})
}

// buildStemOutput finishes a branch with its stem; for a non-branch it only sets the sequencer data.
func (txb *SeqTxBuilder) buildStemOutput(chainOutIdx byte) error {
	if txb.stemInput == nil {
		// Non-branch: stem index stays at the SequencerOutputIndexNone sentinel (0xff).
		txb.SetSequencerData(chainOutIdx, txbuildercore.SequencerOutputIndexNone)
		return nil
	}
	if txb.Library.HasUpgrade7() && !txb.Library.HasUpgrade9() {
		// reveal the salt of the bid the chain predecessor committed to (upgrade 7 only: from
		// upgrade 9 the bonus is fixed and there is no bid)
		util.Assertf(len(txb.TxData.TxConstraints) == ledger.BranchSaltTxConstraintIndex, "branch: the salt must be the first tx constraint")
		salt := bidSalt(txb.privateKey, txb.chainInput.ID.Slot())
		txb.PushTxConstraint(easyfl.InlineDataBytecode(salt[:]))
	}
	// handle stem
	stemLock, dagDeltaData, err := txb.buildStemLock()
	if err != nil {
		return fmt.Errorf("SeqTxBuilder: %w", err)
	}
	stemOut := ledger.NewOutput(func(o *ledger.OutputBuilder) {
		o.WithAmounts(int64(txb.stemInput.Output.TokenBalance()))
		o.WithLock(stemLock)
		// DAGDeltaData inline-data literal at output index 3 (ConstraintIndexChain).
		o.PutConstraint(dagDeltaData.Bytes(), ledger.ConstraintIndexChain)
	})
	stemIdx, err := txb.ProduceOutput(stemOut)
	if err != nil {
		return fmt.Errorf("SeqTxBuilder: %w", err)
	}
	txb.SetSequencerData(chainOutIdx, stemIdx)
	return nil
}

// SetStemAggregates plumbs past-cone-aware values into the stem build path.
// When set, buildStemLock uses these values verbatim and asserts the supply/
// coverage recurrences against the predecessor stem (B3 sanity check). When
// unset, buildStemLock falls back to a local-input-only auto-compute that is
// correct for single-tx past cones (distribute / simple tests).
func (txb *SeqTxBuilder) SetStemAggregates(a StemAggregates) {
	txb.stemAggregates = &a
}

// SetCoverageDelta sets the per-milestone coverage delta written onto the
// sequencer constraint of the produced milestone output. The production
// proposer calls this for EVERY target (branch and non-branch) with the
// attacher-computed value. When unset, resolveCoverageDelta falls back to a
// single-tx-past-cone auto-compute.
func (txb *SeqTxBuilder) SetCoverageDelta(d uint64) {
	txb.coverageDelta = &d
}

// resolveCoverageDelta returns the coverage delta to write onto the sequencer
// constraint. Priority: explicit SetCoverageDelta > stemAggregates (branch test
// path) > single-tx-past-cone auto-compute (sum of consumed token balances).
func (txb *SeqTxBuilder) resolveCoverageDelta() uint64 {
	if txb.coverageDelta != nil {
		return *txb.coverageDelta
	}
	if txb.stemAggregates != nil {
		return txb.stemAggregates.CoverageDelta
	}
	var d uint64
	for _, o := range txb.ConsumedOutputs {
		d += o.TokenBalance()
	}
	return d
}

// buildStemLock assembles the new branch's StemLock. The on-chain recurrence
// drives TotalSupply / TotalCoverage in both paths so the produced stem always
// satisfies the stemLock constraint. The remaining aggregates come either from
// the caller (SetStemAggregates — past-cone-aware) or are auto-computed from
// the txbuilder's local view (single-tx past cone — distribute / simple tests).
// accumulateFrozen = baseline + pastConeDelta + ownDelta, as uint64. See the two
// call sites in buildStemLock for how ownDelta is formed (the producer's
// incremental cone hides its own milestone, so its contribution is added
// explicitly). A negative total is an error, not an assert: an inconsistent cone
// refuses this branch instead of stopping the node. Before library upgrade 3 a stop
// of a delegation frozen without credit could put a negative frozen-coverage cell
// on a sequencer chain (report LPX-014, kb/library_upgrade3.md), which drove the
// total below zero.
func (txb *SeqTxBuilder) accumulateFrozen(baseline uint64, pastConeDelta, ownDelta int64) (uint64, error) {
	acc := int64(baseline) + pastConeDelta + ownDelta
	if acc < 0 {
		return 0, fmt.Errorf("accumulateFrozen: negative frozen coverage %d (baseline=%d delta=%d own=%d)",
			acc, baseline, pastConeDelta, ownDelta)
	}
	return uint64(acc), nil
}

func (txb *SeqTxBuilder) buildStemLock() (*ledger.StemLock, *ledger.DAGDeltaData, error) {
	prevStem, ok := txb.stemInput.Output.StemLock()
	util.Assertf(ok, "buildStemLock: stem input is not a stem output")
	prevDAGDeltaData, ok := txb.stemInput.Output.DAGDeltaData()
	util.Assertf(ok, "buildStemLock: stem input has no stem data")

	// K = txSlot - predBranchSlot. Used by the totalCoverage halving recurrence.
	predTxID := txb.stemInput.ID.TransactionID()
	predBranchSlot := predTxID.Timestamp().Slot
	curSlot := txb.TxData.Timestamp.Slot
	util.Assertf(curSlot >= predBranchSlot, "buildStemLock: curSlot(%d) < predBranchSlot(%d)", curSlot, predBranchSlot)
	k := uint64(curSlot - predBranchSlot)

	var frozenCoverage, slotInflation uint64
	var numConfirmedTransactions, numSeqTransactions, numSeq uint32
	var baselineRoot, oracleCommitment []byte
	oracleCommitted := true
	var err error

	// coverageDelta MUST be the same value written onto the sequencer constraint
	// of this branch's milestone output, because the stemLock total-coverage
	// recurrence reads it from there (_coverageDeltaOfSeqOutput).
	coverageDelta := txb.resolveCoverageDelta()

	chainOutFrozen0 := txb.chainOutAmounts[ledger.AmountIndexFrozenCoverage]
	if a := txb.stemAggregates; a != nil {
		// Past-cone aggregates from the caller — fold in this branch tx's
		// own chain+branch inflation and +1 transaction so the produced stem
		// matches what the milestone attacher will later compute.
		// FrozenCoverage = baseline + past-cone delta + this branch's own
		// milestone frozenCoverage[0]. The producer's incremental cone marks the
		// extend-target milestone as virtually consumed, so a.FrozenCoverageDelta
		// already DELs the baseline own-seq tip but is missing the new tip's ADD;
		// adding chainOutFrozen0 supplies it, matching the verifier's full-cone
		// delta (which includes the branch tx). See kb/archive/shipped/frozen_coverage.md.
		if frozenCoverage, err = txb.accumulateFrozen(a.BaselineFrozenCoverage, a.FrozenCoverageDelta, chainOutFrozen0); err != nil {
			return nil, nil, err
		}
		slotInflation = a.SlotInflation + uint64(txb.chainOutAmounts[ledger.AmountIndexInflation])
		numConfirmedTransactions = a.NumConfirmedTransactions + 1
		// branch tx is itself a sequencer tx (always new): +1. numSeq is already
		// the FINAL distinct-sequencer count (the caller seeded our own sequencer
		// ID), so it is carried verbatim. See StemAggregates doc.
		numSeqTransactions = a.NumSeqTransactions + 1
		numSeq = a.NumSeq
		baselineRoot = a.BaselineRoot
		oracleCommitment = a.OracleCommitment
		oracleCommitted = !a.OracleUncommitted
	} else {
		// Auto-compute fallback (single-tx past cone): slotInflation comes from
		// THIS tx's inflation; numConfirmedTransactions = 1. FrozenCoverage =
		// predecessor stem value + this tx's own frozen-coverage change (produced
		// milestone vs consumed chain predecessor, which here IS the baseline
		// own-seq tip). coverageDelta already resolved above.
		var chainInFrozen0 int64
		if txb.chainInput != nil {
			chainInFrozen0 = txb.chainInput.Output.FrozenCoverage(0)
		}
		if frozenCoverage, err = txb.accumulateFrozen(prevDAGDeltaData.FrozenCoverage, 0, chainOutFrozen0-chainInFrozen0); err != nil {
			return nil, nil, err
		}
		slotInflation = uint64(txb.chainOutAmounts[ledger.AmountIndexInflation])
		numConfirmedTransactions = 1
		// single-tx past cone: this branch tx is the only (sequencer) tx and the
		// only sequencer.
		numSeqTransactions = 1
		numSeq = 1
	}
	// Fall back to deriving baselineRoot if the caller didn't supply it.
	// Prefer the explicit txb.baselineRoot setter (used by the distribute
	// path); otherwise read from the state reader the txbuilder is built on.
	if len(baselineRoot) == 0 {
		switch {
		case len(txb.baselineRoot) > 0:
			baselineRoot = txb.baselineRoot
		case txb.rdr != nil:
			if root := txb.rdr.Root(); root != nil {
				baselineRoot = root.Bytes()
			}
		}
	}

	// On-chain recurrence — same formula the stemLock constraint enforces.
	totalSupply := txb.SuccessorSupply(slotInflation, curSlot)

	// Builder sanity: the accumulated frozen total stays a subset of supply.
	// The stemLock constraint no longer enforces this (frozen tokens are a
	// subset of supply by construction); kept as a belt-and-suspenders assert.
	util.Assertf(frozenCoverage <= totalSupply,
		"buildStemLock: FrozenCoverage(%d) must not exceed TotalSupply(%d)",
		frozenCoverage, totalSupply)
	predTotalCov := prevStem.TotalCoverage
	if k >= 64 {
		predTotalCov = 0
	} else {
		predTotalCov >>= k
	}
	totalCoverage := predTotalCov + coverageDelta

	stemLock := &ledger.StemLock{
		PredecessorOutputID: txb.stemInput.ID,
		VRFProof:            txb.vrfProof,
		TotalSupply:         totalSupply,
		TotalCoverage:       totalCoverage,
		SlotInflation:       slotInflation,
	}
	dagDeltaData := &ledger.DAGDeltaData{
		FrozenCoverage:           frozenCoverage,
		NumConfirmedTransactions: numConfirmedTransactions,
		NumSeqTransactions:       numSeqTransactions,
		NumSeq:                   numSeq,
		BaselineRoot:             baselineRoot,
		// a single-transaction past cone declares nothing: the commitment is then empty
		OracleCommitment:    oracleCommitment,
		HasOracleCommitment: oracleCommitted,
	}
	return stemLock, dagDeltaData, nil
}

// BytesWithInputLoader finalises the sequencer transaction (sequencer
// and stem outputs, input commitment, signature) and returns its raw
// bytes together with a bytes-loader suitable for
// transaction.ParseAndValidate.
func (txb *SeqTxBuilder) BytesWithInputLoader() ([]byte, func(i byte) ([]byte, error), error) {
	if err := txb.buildSequencerAndStemOutputs(); err != nil {
		return nil, nil, fmt.Errorf("SeqTxBuilder: %w", err)
	}
	txb.ComputeInputCommitment()
	txb.SignED25519(txb.privateKey)

	return txb.TxBuilder.Bytes(), txb.LoadInputBytes, nil
}

func (txb *SeqTxBuilder) reservedInputs() (ret int) {
	ret = 1
	if txb.stemInput != nil {
		ret = 2
	}
	return
}

func (txb *SeqTxBuilder) StateReader() multistate.SugaredStateReader {
	return multistate.MakeSugared(txb.rdr)
}

func (txb *SeqTxBuilder) InputsAreFull() bool {
	return txb.NumInputs()+txb.reservedInputs() >= 256
}

// AttachmentCost returns the predicted final attachment cost of the sequencer transaction, as
// transaction.AttachmentCost computes it: inputs and outputs, including the chain output and the stem
// output (if branch) added at finalization, which cost 1 each.
func (txb *SeqTxBuilder) AttachmentCost() int {
	// Current inputs + current outputs + chain output (always 1)
	cost := txb.NumInputs() + txb.NumOutputs() + 1
	if txb.stemInput != nil {
		// Stem output will be added for branch transactions
		cost++
	}
	if txb.Slot() >= transaction.DepositExemptOutputCostFromSlot {
		for _, o := range txb.ProducedOutputs {
			if transaction.CostsAsDepositExempt(o.Lock()) {
				cost += transaction.DepositExemptOutputCost - 1
			}
		}
	}
	return cost
}

func (txb *SeqTxBuilder) Timestamp() base.LedgerTime {
	return txb.TxData.Timestamp
}

func (txb *SeqTxBuilder) Slot() uint32 {
	return txb.TxData.Timestamp.Slot
}

// CurrentCoverageContribution returns tokenBalance + frozenCoverage[epoch 0] of the sequencer chain output being built.
func (txb *SeqTxBuilder) CurrentCoverageContribution() uint64 {
	return uint64(txb.chainOutAmounts[ledger.AmountIndexTokenBalance] +
		txb.chainOutAmounts[ledger.AmountIndexFrozenCoverage])
}

// SuccessorSupply is the TotalSupply a branch of slot with this slot inflation declares on
// its stem, per the on-chain recurrence: the predecessor stem's, plus the slot inflation, less
// the funds burned by library upgrade 8 when the branch crosses it. Only meaningful for branch
// builds (stemInput != nil).
func (txb *SeqTxBuilder) SuccessorSupply(slotInflation uint64, slot uint32) uint64 {
	prevStem, ok := txb.stemInput.Output.StemLock()
	util.Assertf(ok, "SuccessorSupply: stem input is not a stem output")
	return prevStem.TotalSupply + slotInflation - freezeburn.BurnedAt(txb.stemInput.ID.Slot(), slot)
}

// EffectiveName returns the current name from nextSeqData (inherited from predecessor).
func (txb *SeqTxBuilder) EffectiveName() string {
	return txb.nextSeqData.Name()
}

func (txb *SeqTxBuilder) SetName(name string) {
	txb.nextSeqData.SetName(name)
}

type MakeSimpleSequencerTransactionParams struct {
	// sequencer name (set only if != ""
	SeqName string
	// transaction ts
	Timestamp base.LedgerTime
	// predecessor
	ChainInput *ledger.OutputWithChainID
	//
	StemInput *ledger.OutputWithID // it is branch tx if != nil
	// timestamp of the transaction
	// additional inputs to consume. Must be unlockable by chain
	// can contain sender commands to the sequencer
	AdditionalInputs []*ledger.OutputWithID
	// withdraw outputs
	WithdrawOutputs []*ledger.Output
	// Endorsements
	Endorsements []base.TransactionID
	// ExplicitBaseline or nil if none
	ExplicitBaseline *base.TransactionID
	// private key type
	SignatureType byte
	// chain controller
	PrivateKey []byte
	//
	PublicKey []byte
	//
	DoNotInflateMainChain bool
	//
	AttachmentBudget uint16
	// BaselineRoot is the predecessor branch's trie root (24 bytes). Required
	// for branch txs (StemInput != nil) so the produced stem's BaselineRoot
	// matches what the attacher cross-checks (metadata-refactor §9.4).
	BaselineRoot []byte
	// StemAggregates, if non-nil, overrides buildStemLock's local-input-only
	// auto-compute with past-cone-aware values. Set this in tests that build
	// a branch transaction over a multi-tx past cone — the strict attacher
	// check rejects single-tx auto-compute aggregates when the actual past
	// cone has more than one new transaction (metadata-refactor §9.6).
	StemAggregates *StemAggregates
	// CoverageDelta, if non-nil, is declared on the sequencer constraint instead of the sum of the consumed
	// balances, which differs from the coverage the attacher computes once a consumed chain output carries
	// frozen coverage
	CoverageDelta *uint64
}

// MakeSimpleSequencerTransactionWithInputLoader usually used in tests
func MakeSimpleSequencerTransactionWithInputLoader(par MakeSimpleSequencerTransactionParams) ([]byte, func(i byte) ([]byte, error), error) {
	// the chain input's pace is checked by New below, which knows the branch chain-predecessor
	// exemption; duplicating it here would reject valid branches
	if par.StemInput != nil {
		if !ledger.ValidSequencerPace(par.StemInput.Timestamp(), par.Timestamp) {
			return nil, nil, fmt.Errorf("MakeSequencerTransactionWithInputLoader: sequencer pace constraint violated with stem input")
		}
	}
	for _, o := range par.AdditionalInputs {
		if !ledger.ValidSequencerPace(o.Timestamp(), par.Timestamp) {
			return nil, nil, fmt.Errorf("MakeSequencerTransactionWithInputLoader: sequencer pace constraint violated with additional input")
		}
	}
	txb, err := New(Params{
		Timestamp:             par.Timestamp,
		Predecessor:           par.ChainInput,
		Stem:                  par.StemInput,
		SignatureType:         par.SignatureType,
		PrivateKey:            par.PrivateKey,
		PublicKey:             par.PublicKey,
		DoNotInflateMainChain: par.DoNotInflateMainChain,
	})
	if err != nil {
		return nil, nil, fmt.Errorf("MakeSequencerTransactionWithInputLoader: %w", err)
	}
	if par.SeqName != "" {
		txb.SetName(par.SeqName)
	}
	if len(par.BaselineRoot) > 0 {
		// Caller-supplied predecessor branch trie root — used by buildStemLock
		// to populate the produced stem's BaselineRoot (metadata-refactor §9.4).
		txb.baselineRoot = par.BaselineRoot
	}
	if par.StemAggregates != nil {
		txb.SetStemAggregates(*par.StemAggregates)
	}
	if par.CoverageDelta != nil {
		txb.SetCoverageDelta(*par.CoverageDelta)
	}
	for _, endorsement := range par.Endorsements {
		if err = txb.AddEndorsement(endorsement); err != nil {
			return nil, nil, fmt.Errorf("MakeSequencerTransactionWithInputLoader: %w", err)
		}
	}
	if par.ExplicitBaseline != nil {
		if !par.ExplicitBaseline.IsBranchTransaction() {
			return nil, nil, fmt.Errorf("MakeSequencerTransactionWithInputLoader: explicit baseline must be a branch transaction ID, got %s", par.ExplicitBaseline.StringShort())
		}
		txb.PutExplicitBaseline(par.ExplicitBaseline)
	}
	for _, o := range par.AdditionalInputs {
		if err = txb.AddSimpleInput(*o); err != nil {
			return nil, nil, fmt.Errorf("MakeSequencerTransactionWithInputLoader: %w", err)
		}
	}
	for _, o := range par.WithdrawOutputs {
		if err = txb.AddWithdrawOutput(o); err != nil {
			return nil, nil, fmt.Errorf("MakeSequencerTransactionWithInputLoader: %w", err)
		}
	}
	return txb.BytesWithInputLoader()
}

func MakeSimpleSequencerTransaction(par MakeSimpleSequencerTransactionParams) ([]byte, error) {
	txBytes, _, err := MakeSimpleSequencerTransactionWithInputLoader(par)
	return txBytes, err
}

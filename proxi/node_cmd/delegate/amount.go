package delegate

import (
	"fmt"
	"math/rand"
	"os"
	"strconv"
	"time"

	"github.com/lunfardo314/proxima/api"
	apiclient "github.com/lunfardo314/proxima/api/client"
	"github.com/lunfardo314/proxima/consolidator"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/proxi/glb"
	"github.com/lunfardo314/proxima/util"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

var targetChainIDStr string

func initDelegateAmountCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "amount <amount> [flags]",
		Short: `delegates amount to the target sequencer by creating delegation chain output`,
		Args:  cobra.ExactArgs(1),
		Run:   runDelegateAmountCmd,
	}

	glb.AddFlagTarget(cmd)

	cmd.PersistentFlags().StringVarP(&targetChainIDStr, "delegation_target", "q", "", "target sequencer id")
	err := viper.BindPFlag("delegation_target", cmd.PersistentFlags().Lookup("delegation_target"))
	glb.AssertNoError(err)

	addFlagCut(cmd)

	cmd.InitDefaultHelpCmd()
	return cmd
}

func runDelegateAmountCmd(cmd *cobra.Command, args []string) {
	walletData := glb.GetWalletData()

	glb.Infof("wallet account is: %s", walletData.Account.String())

	var err error
	var targetSeqID base.ChainID

	amountInt, err := strconv.Atoi(args[0])
	glb.AssertNoError(err)
	amount := uint64(amountInt)

	requiredCut := delegatorCut(cmd)
	if targetChainIDStr == "" {
		targetSeqID, err = chooseRandomSequencerForDelegation(requiredCut, amount, nil)
		glb.AssertNoError(err)
	} else {
		targetSeqID, err = base.ChainIDFromHexString(targetChainIDStr)
		glb.Assertf(err == nil, "failed parsing target chainID: %v", err)
		warnIfDecommissioning(targetSeqID)
	}

	consts := glb.GetLedgerConstants()
	client := glb.GetClient()

	ti, err := client.GetSequencerTargetInfo(targetSeqID)
	glb.Assertf(err == nil, "cannot retrieve target info for %s: %v", targetSeqID.StringShort(), err)
	assertRoomFor(targetSeqID, ti, amount)

	nowSlot := glb.GetLedgerTimeNow().Slot
	est := estimateDelegation(consts, client, ti, amount, byte(consts.DelegationMaxFrozenEpochs), requiredCut, targetSeqID, nowSlot)
	effCut := confirmDelegationEstimate(est, amount, requiredCut, targetSeqID)

	tagAlongSeqID := glb.GetTagAlongSequencerID()
	glb.Assertf(tagAlongSeqID != nil, "tag-along sequencer not specified")
	feeAmount, err := glb.GetRequiredTagAlongFee(*tagAlongSeqID)
	if err != nil {
		glb.Infof("error getting tag-along fee: %s", err)
		return
	}
	glb.Verbosef("tag-along fee: %s", util.Prox(feeAmount))

	ts := glb.GetLedgerTimeNow()
	if ts.IsSlotBoundary() {
		ts = ts.AddTicks(10)
	}
	walletHolderID := base.HolderIDFromED25519PrivateKey(walletData.PrivateKey)
	minimumAmount, err := consolidator.MinDelegationAmount(client, glb.GetTxLibrary(), consts, txbuildercore.DelegationInitOutputParams{
		Amount:               amount,
		MasterID:             walletHolderID,
		Target:               targetSeqID,
		RequiredInflationCut: effCut,
		StartSlot:            ts.Slot,
	})
	glb.AssertNoError(err)
	glb.Assertf(amount >= minimumAmount, "amount %s is too small: a new delegation must hold at least %s (the minimum inflatable amount or the storage deposit of the delegation output, whichever is larger)",
		util.Prox(amount), glb.ProxAndMotes(minimumAmount))

	needed := amount + feeAmount
	res, err := client.GetOutputsForControllerID(walletData.Account.ControllerID(), apiclient.GetOutputsParams{
		LockType:  api.GetOutputsLockTypeSigLock,
		Chained:   apiclient.NonChainedOnly(),
		SortBy:    api.GetOutputsSortByAmount,
		SortOrder: api.GetOutputsSortOrderDesc,
		ForAmount: needed,
	})
	glb.AssertNoError(err)
	glb.PrintLRB(&res.LRBID)
	walletOutputs := res.Outputs
	glb.Assertf(res.AvailableAmount >= needed, "not enough tokens. Needed %s, got %s", util.Prox(needed), util.Prox(res.AvailableAmount))
	sumIn := uint64(0)
	for _, o := range walletOutputs {
		sumIn += o.Output.TokenBalance()
	}
	amount += glb.DustChange(sumIn, needed, walletHolderID, "the delegation")

	// Precompute the input timestamp floor (pure data, no clock).
	var maxInputTs base.LedgerTime
	for _, in := range walletOutputs {
		maxInputTs = base.MaximumTime(maxInputTs, in.Timestamp())
	}

	prompt := fmt.Sprintf("delegate amount %s to sequencer %s (delegator cut %d promille, plus tag-along fee %s)?",
		glb.ProxAndMotes(amount), targetSeqID.String(), effCut, util.Prox(feeAmount))
	if !glb.YesNoPrompt(prompt, true) {
		glb.Infof("exit")
		os.Exit(0)
	}

	// Stamp + build + sign AFTER the prompt so the timestamp reflects the
	// moment of submission. The delegation output embeds a chain origin whose
	// originSlot must equal the tx slot (chain.easyfl), so the output is
	// composed with the finalised slot here.
	ts = glb.GetLedgerTimeNow()
	if ts.IsSlotBoundary() {
		ts = ts.AddTicks(10)
	}
	ts = base.MaximumTime(ts, maxInputTs)

	// Wasm-style build via txbuildercore + helpers.
	txLib := glb.GetTxLibrary()
	txb := txbuildercore.New(0)

	consumedBytes := make([][]byte, 0, len(walletOutputs))
	totalAmountConsumed := uint64(0)
	for i, in := range walletOutputs {
		b := in.Output.Bytes()
		txb.ConsumeOutput(b, in.ID)
		consumedBytes = append(consumedBytes, b)
		totalAmountConsumed += in.Output.TokenBalance()
		if i == 0 {
			txb.PutSignatureUnlock(0)
		} else {
			err := txb.PutUnlockReference(byte(i), ledger.ConstraintIndexLock, 0)
			glb.AssertNoError(err)
		}
	}

	delegationOut, err := txLib.NewDelegationInitOutput(txbuildercore.DelegationInitOutputParams{
		Amount:               amount,
		MasterID:             walletHolderID,
		Target:               targetSeqID,
		RequiredInflationCut: effCut,
		StartSlot:            ts.Slot,
	})
	glb.AssertNoError(err)
	delegationOutputIdx := txb.ProduceOutput(delegationOut.Bytes())

	tagAlongOut, err := txbuildercore.NewTagAlongOutput(txLib, feeAmount, *tagAlongSeqID, walletHolderID)
	glb.AssertNoError(err)
	txb.ProduceOutput(tagAlongOut.Bytes())

	totalProducedFixed := amount + feeAmount
	if totalAmountConsumed > totalProducedFixed {
		remainderOut, err := txbuildercore.NewSigLockOutput(txLib, totalAmountConsumed-totalProducedFixed, walletHolderID)
		glb.AssertNoError(err)
		txb.ProduceOutput(remainderOut.Bytes())
	}

	glb.SetTimestamp(txb, ts)
	txb.ComputeInputCommitment()
	txb.SignED25519(walletData.PrivateKey)

	txBytes := txb.Bytes()
	txid, err := txbuildercore.TxIDFromBytes(txBytes)
	glb.AssertNoError(err)

	delegationOid, err := base.NewOutputID(txid, delegationOutputIdx)
	glb.AssertNoError(err)
	delegationID := base.MakeOriginChainID(delegationOid)
	glb.Infof("\ndelegation ID is %s", delegationID.String())

	if err := glb.SubmitAndDisplay(txBytes, consumedBytes...); err != nil {
		os.Exit(1)
	}
	_ = client // declared earlier for the input fetch only
	glb.TrackTxInclusion(txid, 2*time.Second)
}

// chooseRandomSequencerForDelegation draws the target by the delegation
// rating (kb/sequencer_rating.md) among the sequencers active in the LRB
// state that leave a delegator at least requiredCut and have room for amount
// under their max_frozen bound. from is the target the delegation leaves, nil
// for a new one: when it is decommissioning or down, its eligible alt_target
// is taken instead of the draw (kb/seq_decommission.md).
func chooseRandomSequencerForDelegation(requiredCut uint16, amount uint64, from *base.ChainID) (base.ChainID, error) {
	all, lrbSlot, err := sequencerListing()
	if err != nil {
		return base.ChainID{}, err
	}
	active := make([]txbuildercore.SequencerCandidate, 0, len(all))
	for _, c := range all {
		if c.Active(lrbSlot) {
			active = append(active, c)
		}
	}
	if from != nil {
		if cur, ok := all[*from]; ok {
			alt, why := consolidator.AlternativeTarget(cur, all, lrbSlot, glb.GetLedgerConstants().DelegationEpochSlots, amount, glb.GetTagAlongMaxFee())
			if alt != nil && alt.ShareLeft < requiredCut {
				why = fmt.Sprintf("alt_target %s leaves %d promille, under the required %d", alt.ID.StringShort(), alt.ShareLeft, requiredCut)
				alt = nil
			}
			if alt != nil {
				ok, err := countRoomNow()(*alt)
				if err != nil {
					return base.ChainID{}, err
				}
				if ok {
					glb.Infof("sequencer %s is decommissioning or down: its alt_target %s is taken", from.StringShort(), alt.ID.StringShort())
					return alt.ID, nil
				}
				why = fmt.Sprintf("alt_target %s has every epoch it can freeze into at its max_frozen_delegations cap", alt.ID.StringShort())
			}
			if why != "" {
				glb.Infof("warning: sequencer %s: %s; drawing a random target", from.StringShort(), why)
			}
		}
	}
	// a stop request pays the target's tag-along fee: targets asking more than the ceiling are left out
	eligible := txbuildercore.DelegationCandidates(txbuildercore.FeeAtMost(active, glb.GetTagAlongMaxFee()), requiredCut, amount)
	if len(eligible) == 0 {
		return base.ChainID{}, fmt.Errorf("none of the %d sequencers active in the last %d slots leaves delegators at least %d promille and has room for %s under its max_frozen bound",
			len(active), txbuildercore.ActiveSequencerSlots, max(requiredCut, 1), util.Prox(amount))
	}
	drawn, err := consolidator.DrawDelegationTarget(eligible, nil, amount, rand.Int63n, countRoomNow())
	if err != nil {
		return base.ChainID{}, err
	}
	glb.Infof("target sequencer drawn by price and capital fit among %d candidates: %s (leaves %d promille)",
		len(eligible), drawn.ID.StringShort(), drawn.ShareLeft)
	return drawn.ID, nil
}

// sequencerListing is every sequencer in the LRB state, active or not, by chain ID, and the LRB slot.
func sequencerListing() (map[base.ChainID]txbuildercore.SequencerCandidate, uint32, error) {
	outs, lrbID, err := glb.GetClient().GetAllSequencerOutputs()
	if err != nil {
		return nil, 0, err
	}
	consts := glb.GetLedgerConstants()
	active, inactive := apiclient.SequencerCandidates(outs, lrbID, consts.MinSequencerBalance, consts.MinSequencerCoverage)
	ret := make(map[base.ChainID]txbuildercore.SequencerCandidate, len(active)+len(inactive))
	for _, c := range append(active, inactive...) {
		ret[c.ID] = c
	}
	return ret, lrbID.Slot(), nil
}

// warnIfDecommissioning warns when a target chosen by the holder carries the decommissioning
// hint: it is still used, and still freezes while it has room.
func warnIfDecommissioning(seqID base.ChainID) {
	o, _, err := glb.GetClient().GetChainOutput(seqID)
	if err != nil {
		return
	}
	if sd, err := ledger.ParseSequencerData(o.Output); err == nil && sd.IsDecommissioning() {
		alt := "none"
		if a := sd.AlternativeTarget(); a != nil {
			alt = a.String()
		}
		glb.Infof("warning: sequencer %s is decommissioning (alt_target %s)", seqID.String(), alt)
	}
}

// targetHint is " (decommissioning)", " (down)" or both for a delegation target, empty otherwise.
func targetHint(c txbuildercore.SequencerCandidate, known bool, lrbSlot uint32) string {
	ret := ""
	if !known {
		return " (not a sequencer in the LRB state)"
	}
	if c.Decommissioning {
		ret += " (decommissioning)"
	}
	if c.Down(lrbSlot, glb.GetLedgerConstants().DelegationEpochSlots) {
		ret += " (down)"
	}
	return ret
}

// countRoomNow is the per-epoch count cap check of a target at the current slot.
func countRoomNow() func(c txbuildercore.SequencerCandidate) (bool, error) {
	return consolidator.FreezeCountRoom(glb.GetClient(), glb.GetTxLibrary(), glb.GetLedgerConstants(), glb.GetLedgerTimeNow().Slot)
}

// assertRoomFor refuses a delegation or top-up of amount to a sequencer that
// would not freeze it: its max_frozen bound leaves no room for the amount, or
// its max_frozen_delegations cap is 0 or reached in every epoch a freeze can
// run to.
func assertRoomFor(targetID base.ChainID, ti *api.SequencerTargetInfo, amount uint64) {
	consts := glb.GetLedgerConstants()
	c := txbuildercore.SequencerCandidate{ID: targetID, MaxFrozen: ti.MaxFrozen, MaxFrozenDelegations: ti.MaxFrozenDelegations,
		Balance: ti.TokenBalance, MinBalance: consts.MinSequencerBalance}
	if len(ti.FrozenCoverage) > 0 && ti.FrozenCoverage[0] > 0 {
		c.FrozenCoverage = uint64(ti.FrozenCoverage[0])
	}
	if ti.TokenBalance < consts.MinSequencerBalance {
		// from library upgrade 7 the sequencer may freeze by coverage instead, and it freezes the
		// delegations waiting for it in one milestone: they count beside this one
		coverage := ti.TokenBalance + c.FrozenCoverage + amount
		if consts.MinSequencerCoverage > 0 {
			coverage += unfrozenDelegatedTo(targetID, consts)
		}
		glb.Assertf(consts.QualifiesForBranch(ti.TokenBalance, coverage),
			"sequencer %s holds %s of its own, under the bound %s, and its coverage with the delegations waiting for it and this one would be %s, under the bound %s: it cannot freeze a delegation",
			ti.SequencerID, util.Prox(ti.TokenBalance), util.Prox(consts.MinSequencerBalance), util.Prox(coverage), util.Prox(consts.MinSequencerCoverage))
	}
	maxFrozen := "default"
	if ti.MaxFrozen != nil {
		maxFrozen = util.Prox(*ti.MaxFrozen)
	}
	glb.Assertf(c.HasRoomFor(amount), "sequencer %s does not take %s: its freeze caps leave no room (max_frozen %s, frozen now %s, max_frozen_delegations %s)",
		ti.SequencerID, util.Prox(amount), maxFrozen, util.Prox(c.FrozenCoverage), capString(ti.MaxFrozenDelegations))
	ok, err := countRoomNow()(c)
	glb.AssertNoError(err)
	if !ok {
		glb.Assertf(false, "sequencer %s has every epoch it can freeze into at its max_frozen_delegations cap %d", ti.SequencerID, *ti.MaxFrozenDelegations)
	}
}

// unfrozenDelegatedTo is the balance of the delegations targeting the sequencer that are not frozen
// now: what it would freeze beside a new delegation.
func unfrozenDelegatedTo(targetID base.ChainID, consts *txbuildercore.Constants) uint64 {
	res, err := glb.GetClient().GetOutputsForControllerID(targetID[:], apiclient.GetOutputsParams{
		LockType:   api.GetOutputsLockTypeDelegateTarget,
		Chained:    apiclient.ChainedOnly(),
		MaxOutputs: api.GetOutputsIterationCap,
	})
	glb.AssertNoError(err)
	slot := glb.GetLedgerTimeNow().Slot
	var ret uint64
	for _, o := range res.Outputs {
		if v, ok, err := glb.GetTxLibrary().ParseDelegationOutput(o.Output.Output, o.ID); err == nil && ok && !v.IsInFrozenSlot(slot, consts) {
			ret += o.Output.TokenBalance()
		}
	}
	return ret
}

func capString(v *uint32) string {
	if v == nil {
		return "default"
	}
	return util.Th(*v)
}

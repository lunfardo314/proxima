package seq_cmd

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/proxi/glb"
	"github.com/lunfardo314/proxima/sequencer/oracle"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/smallkv"
	"github.com/spf13/cobra"
)

func initSeqSetCmd() *cobra.Command {
	setCmd := &cobra.Command{
		Use:   "set-params",
		Short: `update sequencer parameters (name, fee, sequencer cut, greedy, pace, enforce_freeze_bounds, min_topup, max_frozen, max_frozen_delegations, bonus, decommissioning, alt_target, oracle values, declare_version), or replace them wholesale with --json`,
		Args:  cobra.NoArgs,
		Run:   runSeqSetCmd,
	}

	glb.AddFlagTarget(setCmd)

	setCmd.Flags().String("name", "", "sequencer name")
	setCmd.Flags().Uint64("fee", 0, "minimum tag-along fee")
	setCmd.Flags().Uint16("margin", 0, "sequencer (inflation) cut in promille (0-1000)")
	setCmd.Flags().Uint16("profit_cut", 0, "synonym of --margin")
	setCmd.Flags().Bool("greedy", false, "greedy flag")
	setCmd.Flags().Uint8("pace", 0, "pace value (ticks)")
	setCmd.Flags().Bool("enforce_freeze_bounds", false, "enforce the coverage contribution upper bound when freezing delegations")
	setCmd.Flags().Uint64("min_topup", 0, "minimum top-up request accepted, in motes; the sequencer applies a floor of 90 PROX whatever is set")
	setCmd.Flags().String("max_frozen", "", "most frozen coverage the sequencer takes on, in motes, or 'unlimited'; 0 freezes nothing, the slow way to wind a sequencer down")
	setCmd.Flags().String("max_frozen_delegations", "", fmt.Sprintf("most delegations the sequencer freezes into any one epoch, or 'default' (%d); 0 freezes nothing", seqdata.DefaultMaxFrozenDelegations))
	setCmd.Flags().String("bonus", "", fmt.Sprintf("branch bonus asked from library upgrade 7, in motes (1 to %d), or 'default' (%d); the smaller, the better the chance of a tied branch", seqdata.DefaultBranchBonus, seqdata.DefaultBranchBonus))
	setCmd.Flags().Bool("decommissioning", false, "announce that the sequencer plans to stop: wallets no longer draw it as a delegation target and move delegations off it (kb/seq_decommission.md); the sequencer itself behaves as before")
	setCmd.Flags().String("alt_target", "", "sequencer chain ID suggested to delegators while this one is decommissioning or down, or 'none'; must be a sequencer chain in the LRB state")
	setCmd.Flags().StringArray("set-oracle-value", nil, "set a static oracle value the sequencer declares once per slot, as key:value (the key up to the first ':'; the value UTF-8, or 0x followed by hex); may be repeated (kb/oracle_data.md)")
	setCmd.Flags().Uint32("until-slot", 0, "with --set-oracle-value: declare the values up to this slot inclusive, then stop; without it they are declared until removed")
	setCmd.Flags().StringArray("remove-oracle-value", nil, "remove the oracle entry of this key; may be repeated")
	setCmd.Flags().String("declare_version", "", "declare the node's version as oracle data, key '"+oracle.KeyVersion+"', every slot: true, false, or 'default' to leave it to the node config, where it is on unless set otherwise")
	setCmd.Flags().String("json", "", "replace the whole sequencer data with this JSON object; cannot be combined with the per-field flags")

	setCmd.InitDefaultHelpCmd()
	return setCmd
}

func runSeqSetCmd(cmd *cobra.Command, _ []string) {
	seqID := sequencerInQuestion()
	glb.Infof("sequencer id: %s", seqID.String())

	// Fetch current sequencer data.
	clnt := glb.GetClient()
	seqOut, _, err := clnt.GetChainOutput(seqID)
	glb.AssertNoError(err)

	currentSD, err := ledger.ParseSequencerData(seqOut.Output)
	if err != nil {
		currentSD = seqdata.SequencerData{}
	}

	// Apply only explicitly changed flags.
	newSD := currentSD.Clone()
	changed := false

	// --json replaces the whole object, including any keys this build does not
	// recognise. It is the escape hatch for setting fields the per-field flags
	// do not cover, so combining it with them would be ambiguous.
	if cmd.Flags().Changed("json") {
		for _, f := range []string{"name", "fee", "margin", "profit_cut", "greedy", "pace", "enforce_freeze_bounds", "min_topup", "max_frozen", "max_frozen_delegations", "bonus", "decommissioning", "alt_target", "set-oracle-value", "until-slot", "remove-oracle-value", "declare_version"} {
			glb.Assertf(!cmd.Flags().Changed(f), "--json cannot be combined with --%s", f)
		}
		raw, _ := cmd.Flags().GetString("json")
		parsed, err := seqdata.FromBytes([]byte(raw))
		glb.AssertNoError(err)
		glb.Assertf(parsed.ProfitPromille <= 1000, "sequencer cut must be 0-1000 promille")
		newSD = &parsed
		changed = true
	}

	if cmd.Flags().Changed("name") {
		v, _ := cmd.Flags().GetString("name")
		glb.Assertf(len(v) <= 6, "name must be empty (reset to default) or 1 to 6 characters")
		newSD.SetName(v)
		changed = true
	}
	if cmd.Flags().Changed("fee") {
		v, _ := cmd.Flags().GetUint64("fee")
		newSD.SetMinimumFee(v)
		changed = true
	}
	// --margin and --profit_cut are the same sequencer (inflation) cut. Giving
	// both is only accepted when they agree, so a typo cannot silently pick one.
	if marginFlag, ok := changedCutFlag(cmd); ok {
		glb.Assertf(marginFlag <= 1000, "sequencer cut must be 0-1000 promille")
		newSD.SetSeqProfitMarginPromille(marginFlag)
		changed = true
	}
	if cmd.Flags().Changed("greedy") {
		v, _ := cmd.Flags().GetBool("greedy")
		newSD.SetGreedy(v)
		changed = true
	}
	if cmd.Flags().Changed("pace") {
		v, _ := cmd.Flags().GetUint8("pace")
		newSD.SetPace(v)
		changed = true
	}
	if cmd.Flags().Changed("enforce_freeze_bounds") {
		v, _ := cmd.Flags().GetBool("enforce_freeze_bounds")
		newSD.SetEnforceFreezeBounds(v)
		changed = true
	}
	if cmd.Flags().Changed("bonus") {
		if glb.GetLedgerConstants().UpgradeIndex >= 9 {
			glb.Infof("warning: from library upgrade 9 the branch bonus is fixed, the bonus setting has no effect")
		}
		v, _ := cmd.Flags().GetString("bonus")
		if v == "default" {
			newSD.RemoveBranchBonus()
		} else {
			amount, err := strconv.ParseUint(v, 10, 64)
			glb.Assertf(err == nil && amount >= seqdata.MinBranchBonus && amount <= seqdata.DefaultBranchBonus,
				"--bonus must be a number of motes from %d to %d, or 'default'", seqdata.MinBranchBonus, seqdata.DefaultBranchBonus)
			newSD.SetBranchBonus(amount)
		}
		changed = true
	}
	if cmd.Flags().Changed("min_topup") {
		v, _ := cmd.Flags().GetUint64("min_topup")
		newSD.SetMinimumTopUp(v)
		changed = true
	}
	if cmd.Flags().Changed("max_frozen") {
		v, _ := cmd.Flags().GetString("max_frozen")
		if v == "unlimited" {
			newSD.RemoveMaxFrozenCoverage()
		} else {
			bound, err := strconv.ParseUint(v, 10, 64)
			glb.Assertf(err == nil, "--max_frozen must be a number of motes or 'unlimited'")
			newSD.SetMaxFrozenCoverage(bound)
		}
		changed = true
	}
	if cmd.Flags().Changed("max_frozen_delegations") {
		v, _ := cmd.Flags().GetString("max_frozen_delegations")
		if v == "default" {
			newSD.RemoveMaxFrozenDelegationsPerEpoch()
		} else {
			n, err := strconv.ParseUint(v, 10, 32)
			glb.Assertf(err == nil, "--max_frozen_delegations must be a number or 'default'")
			newSD.SetMaxFrozenDelegationsPerEpoch(uint32(n))
		}
		changed = true
	}

	if cmd.Flags().Changed("decommissioning") {
		v, _ := cmd.Flags().GetBool("decommissioning")
		newSD.SetDecommissioning(v)
		changed = true
	}
	altTargetSet := cmd.Flags().Changed("json") && newSD.AlternativeTarget() != nil
	if cmd.Flags().Changed("alt_target") {
		v, _ := cmd.Flags().GetString("alt_target")
		if v == "none" {
			newSD.SetAlternativeTarget(nil)
		} else {
			alt, err := base.ChainIDFromHexString(v)
			glb.Assertf(err == nil, "--alt_target must be a chain ID or 'none'")
			newSD.SetAlternativeTarget(&alt)
			altTargetSet = true
		}
		changed = true
	}
	if altTargetSet {
		assertAltTargetKnown(seqID, *newSD.AlternativeTarget())
	}
	if applyOracleFlags(cmd, newSD) {
		changed = true
	}
	if cmd.Flags().Changed("declare_version") {
		v, _ := cmd.Flags().GetString("declare_version")
		newSD.DeclareVersion = nil
		if v != "default" {
			on, err := strconv.ParseBool(v)
			glb.Assertf(err == nil, "--declare_version must be true, false or 'default'")
			newSD.DeclareVersion = &on
		}
		changed = true
	}

	if !changed {
		glb.Infof("no flags specified, nothing to change")
		glb.Infof("current sequencer data:\n%s", currentSD.Lines("  ").String())
		return
	}

	// The key is needed only to change something: without flags the command is a read-only display,
	// for any sequencer. The sequencer rejects a set-params request from anyone but its controller,
	// so refuse to pay the fee for one that cannot take effect.
	walletData := glb.GetWalletData()
	lib := glb.GetTxLibrary()
	walletHolderID := base.HolderIDFromED25519PrivateKey(walletData.PrivateKey)
	glb.Assertf(isControlledBy(lib, seqOut, walletHolderID),
		"sequencer %s is not controlled by this wallet (%s)", seqID.String(), ledger.SigLock(walletHolderID).String())

	glb.Infof("current:\n%s", currentSD.Lines("  ").String())
	glb.Infof("new:\n%s", newSD.Lines("  ").String())

	// Get the minimum tag-along fee from the sequencer.
	fee, err := glb.GetRequiredTagAlongFee(seqID)
	if err != nil {
		glb.Infof("error getting tag-along fee: %s", err)
		return
	}
	// The request must also satisfy the minimum it asks the sequencer to
	// declare: the backlog re-checks enrolled outputs against the fee of the
	// latest own milestone, and the milestone that consumes this request is
	// the first one to declare the new fee. Paying less would drop the request
	// from the backlog before an orphaned milestone could be retried.
	fee = max(fee, newSD.MinimumFee())
	glb.Verbosef("tag-along fee: %s", util.Prox(fee))

	ts := glb.GetLedgerTimeNow()
	if ts.IsSlotBoundary() {
		ts = ts.AddTicks(12)
	}

	// Pull wallet inputs (all sigLock-controlled outputs).
	walletOutputs, _, amountInWallet, err := clnt.GetTransferableOutputs(walletData.Account, 255)
	glb.AssertNoError(err)
	glb.Assertf(len(walletOutputs) > 0, "wallet has no outputs to create transaction")
	glb.Assertf(amountInWallet >= fee, "not enough balance: have %s, need %s", util.Prox(amountInWallet), util.Prox(fee))

	txb := txbuildercore.New(0)
	consumedBytes := make([][]byte, 0, len(walletOutputs))
	for i, in := range walletOutputs {
		b := in.Output.Bytes()
		txb.ConsumeOutput(b, in.ID)
		consumedBytes = append(consumedBytes, b)
		if i == 0 {
			txb.PutSignatureUnlock(0)
		} else {
			err := txb.PutUnlockReference(byte(i), ledger.ConstraintIndexLock, 0)
			glb.AssertNoError(err)
		}
	}

	// Compose the set-seq-data sequencer-request output (code 2, sequencer/txbuilder_seq/commands.md).
	// The request is itself the tag-along paying the fee, its sender the wallet signing
	// this transaction. The payload carries the whole new data as JSON, and the sequencer
	// replaces its data with it rather than merging, which is why newSD starts from the
	// data now on the chain.
	params := smallkv.New()
	params.Set(txbuilder_seq.FieldSetSequencerDataBinary, newSD.Bytes())
	fee += glb.DustChange(amountInWallet, fee, walletHolderID, "the request's fee")
	reqOut, err := lib.NewSequencerRequestOutput(
		fee,
		seqID,
		walletHolderID,
		txbuilder_seq.RequestCodeSetSequencerData,
		&params,
	)
	glb.AssertNoError(err)
	txb.ProduceOutput(reqOut.Bytes())

	// Remainder back to wallet.
	if amountInWallet > fee {
		remainderOut, err := txbuildercore.NewSigLockOutput(lib, amountInWallet-fee, walletHolderID)
		glb.AssertNoError(err)
		txb.ProduceOutput(remainderOut.Bytes())
	}

	prompt := fmt.Sprintf("\nupdate sequencer %s parameters?", seqID.String())
	if !glb.YesNoPrompt(prompt, true) {
		glb.Infof("exit")
		os.Exit(0)
	}

	// Stamp + sign AFTER the prompt so the timestamp reflects the moment of
	// submission rather than the moment we offered the prompt; otherwise a
	// slow confirmation makes the tx "born stale".
	ts = glb.GetLedgerTimeNow()
	if ts.IsSlotBoundary() {
		ts = ts.AddTicks(12)
	}
	for _, in := range walletOutputs {
		ts = base.MaximumTime(ts, in.Timestamp())
	}
	glb.SetTimestamp(txb, ts)
	txb.ComputeInputCommitment()
	txb.SignED25519(walletData.PrivateKey)

	txBytes := txb.Bytes()
	txid, err := txbuildercore.TxIDFromBytes(txBytes)
	glb.AssertNoError(err)

	glb.Infof("submitting the transaction...")

	if err := glb.SubmitAndDisplay(txBytes, consumedBytes...); err != nil {
		os.Exit(1)
	}

	if glb.NoWait() {
		return
	}
	glb.TrackTxInclusion(txid, time.Second)
}

// changedCutFlag reads the sequencer (inflation) cut from whichever of the
// synonymous --margin / --profit_cut flags was given.
func changedCutFlag(cmd *cobra.Command) (uint16, bool) {
	margin, _ := cmd.Flags().GetUint16("margin")
	profitCut, _ := cmd.Flags().GetUint16("profit_cut")
	switch {
	case cmd.Flags().Changed("margin") && cmd.Flags().Changed("profit_cut"):
		glb.Assertf(margin == profitCut, "--margin and --profit_cut are synonyms and must agree")
		return margin, true
	case cmd.Flags().Changed("margin"):
		return margin, true
	case cmd.Flags().Changed("profit_cut"):
		return profitCut, true
	}
	return 0, false
}

// assertAltTargetKnown refuses an alt_target that is the sequencer itself or not a sequencer chain
// in the LRB state: a chain nobody knows is no target anyone can check.
func assertAltTargetKnown(seqID, alt base.ChainID) {
	glb.Assertf(alt != seqID, "alt_target cannot be the sequencer itself")
	outs, _, err := glb.GetClient().GetAllSequencerOutputs()
	glb.AssertNoError(err)
	_, ok := outs[alt]
	glb.Assertf(ok, "alt_target %s is not a sequencer chain in the LRB state", alt.String())
}

// applyOracleFlags applies --set-oracle-value, --until-slot and --remove-oracle-value to the sequencer
// data; it reports whether anything changed.
func applyOracleFlags(cmd *cobra.Command, sd *seqdata.SequencerData) (changed bool) {
	glb.Assertf(!cmd.Flags().Changed("until-slot") || cmd.Flags().Changed("set-oracle-value"), "--until-slot needs --set-oracle-value")
	var until *uint32
	if cmd.Flags().Changed("until-slot") {
		v, _ := cmd.Flags().GetUint32("until-slot")
		now := glb.GetLedgerTimeNow().Slot
		glb.Assertf(v >= now, "--until-slot %d is already past (current slot %d)", v, now)
		until = &v
	}
	removes, _ := cmd.Flags().GetStringArray("remove-oracle-value")
	for _, k := range removes {
		sd.RemoveOracleValue(k)
		changed = true
	}
	sets, _ := cmd.Flags().GetStringArray("set-oracle-value")
	for _, kv := range sets {
		key, value, found := strings.Cut(kv, ":")
		glb.Assertf(found, "--set-oracle-value %q: expected key:value", kv)
		glb.Assertf(!oracle.IsBuiltin(key), "--set-oracle-value %s: the sequencer provides this value itself", key)
		glb.AssertNoError(sd.SetOracleValue(key, value, until))
		changed = true
	}
	return
}

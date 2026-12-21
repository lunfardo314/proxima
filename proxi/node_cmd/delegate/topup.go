package delegate

import (
	"fmt"
	"os"
	"sort"
	"strconv"
	"time"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/api/client"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/proxi/glb"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util"
	"github.com/spf13/cobra"
)

// `topup` adds tokens to one of the wallet's delegations. One the master can
// consume now is topped up and re-delegated by `delegate chain --add`, for the
// tag-along fee. A frozen one is topped up through its target with a top-up
// request (kb/delegation_topup.md): a tag-along to the target carrying the
// amount, which the target adds in place, freeze and share unchanged. The
// consolidator applies the same rule unattended; a person at a terminal has
// already decided, so this command reports the situation and does what it is
// told.
func initDelegationTopUpCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "topup <amount>",
		Short: `adds tokens from the wallet to an existing delegation, frozen or not`,
		Args:  cobra.ExactArgs(1),
		Run:   runDelegationTopUpCmd,
	}
	cmd.PersistentFlags().String("delegation", "", "delegation to top up (default: the wallet's smallest one); from library upgrade 7 any delegation, the wallet's or not")
	cmd.InitDefaultHelpCmd()
	return cmd
}

// topUpCandidate is one of the wallet's delegations, classified for display.
type topUpCandidate struct {
	view    *txbuildercore.DelegationOutputView
	oid     base.OutputID
	balance uint64
}

func runDelegationTopUpCmd(cmd *cobra.Command, args []string) {
	amount, err := strconv.ParseUint(args[0], 10, 63)
	glb.AssertNoError(err)
	glb.Assertf(amount > 0, "amount must be > 0")

	walletData := glb.GetWalletData()
	lib := glb.GetTxLibrary()
	consts := glb.GetLedgerConstants()
	clnt := glb.GetClient()
	slot := glb.GetLedgerTimeNow().Slot

	res, err := clnt.GetOutputsForControllerID(walletData.Account.ControllerID(), client.GetOutputsParams{
		LockType:   api.GetOutputsLockTypeDelegateMaster,
		Chained:    client.ChainedOnly(),
		MaxOutputs: api.GetOutputsIterationCap,
	})
	glb.AssertNoError(err)
	glb.PrintLRB(&res.LRBID)

	all := make([]*topUpCandidate, 0, len(res.Outputs))
	for _, o := range res.Outputs {
		view, ok, err := lib.ParseDelegationOutput(o.Output.Output, o.ID)
		if err != nil || !ok || !view.StandardLayout {
			// a delegation planted under this master with foreign constraints is never topped up
			continue
		}
		all = append(all, &topUpCandidate{view: view, oid: o.ID, balance: o.Output.TokenBalance()})
	}
	var chosen *topUpCandidate
	if s, _ := cmd.Flags().GetString("delegation"); s != "" {
		id, err := base.ChainIDFromHexString(s)
		glb.AssertNoError(err)
		for _, c := range all {
			if c.view.ChainID == id {
				chosen = c
			}
		}
		if chosen == nil {
			// from library upgrade 7 anyone may top up a delegation, through a request to its target
			glb.Assertf(consts.MinSequencerCoverage > 0,
				"delegation %s is not controlled by this wallet; topping up another's needs library upgrade 7", id.StringShort())
			requestTopUp(otherDelegation(id), amount)
			return
		}
	} else {
		glb.Assertf(len(all) > 0, "no delegation controlled by %s", walletData.Account.String())
		// smallest first, so balances even out across delegations
		sort.Slice(all, func(i, j int) bool { return all[i].balance < all[j].balance })
		chosen = all[0]
	}
	glb.Infof("topping up %s (%s, %s)", chosen.view.ChainID.StringShort(), util.Prox(chosen.balance), accessLabel(chosen, slot, consts))
	if !chosen.view.IsInFrozenSlot(slot, consts) {
		delegateChainWithAdd(cmd, chosen.view.ChainID, amount)
		return
	}
	requestTopUp(chosen, amount)
}

// otherDelegation is the delegation with the given chain ID, read from the LRB state, whoever its
// master is.
func otherDelegation(id base.ChainID) *topUpCandidate {
	o, _, err := glb.GetClient().GetChainOutput(id)
	glb.AssertNoError(err)
	view, ok, err := glb.GetTxLibrary().ParseDelegationOutput(o.Output.Output, o.ID)
	glb.AssertNoError(err)
	glb.Assertf(ok, "%s is not a delegation", id.String())
	// the node chose the output: it must be the delegation asked for, not another one the request would pay into
	glb.Assertf(view.ChainID == id, "the node returned delegation %s for %s", view.ChainID.String(), id.String())
	glb.Infof("topping up %s (%s), delegated by %s to %s", id.String(), util.Prox(o.Output.TokenBalance()),
		ledger.SigLock(view.MasterID).String(), view.Target.String())
	return &topUpCandidate{view: view, oid: o.ID, balance: o.Output.TokenBalance()}
}

// accessLabel says who can spend the delegation in the current slot.
func accessLabel(d *topUpCandidate, slot uint32, c *txbuildercore.Constants) string {
	switch {
	case d.view.IsMarkedOnHold():
		return "on hold"
	case d.view.IsInFrozenSlot(slot, c):
		return fmt.Sprintf("frozen until slot %d", d.view.UnfreezeSlot(c))
	case d.view.IsMarkedFrozen():
		return "inside its safe revocation window"
	default:
		return "not frozen"
	}
}

// requestTopUp sends the top-up request for a frozen delegation: the wallet's
// outputs are consumed, the request carries the amount, the rest returns to
// the wallet. The target has the tag-along window to take it; after that the
// request is the wallet's again and `proxi node compact` or the consolidator
// reclaims it, and after the reclaim window anybody may, so the outcome is
// worth watching.
func requestTopUp(d *topUpCandidate, amount uint64) {
	walletData := glb.GetWalletData()
	lib := glb.GetTxLibrary()
	consts := glb.GetLedgerConstants()
	clnt := glb.GetClient()
	walletHolderID := base.HolderIDFromED25519PrivateKey(walletData.PrivateKey)

	walletOutputs, _, amountInWallet, err := clnt.GetTransferableOutputs(walletData.Account, 255)
	glb.AssertNoError(err)
	glb.Assertf(amountInWallet >= amount, "wallet holds %s, less than the %s to add", util.Prox(amountInWallet), util.Prox(amount))
	walletOutputs, sumIn := glb.TakeOutputs(walletOutputs, amount)
	amount += glb.DustChange(sumIn, amount, walletHolderID, "the top-up")

	// what the target will check before taking the request
	seqOut, _, err := clnt.GetChainOutput(d.view.Target)
	glb.AssertNoError(err)
	target := api.SequencerCandidate(d.view.Target, &seqOut.OutputWithID, &seqOut.ChainConstraint)
	if target.Decommissioning {
		glb.Infof("warning: sequencer %s is decommissioning", target.ID.String())
	}
	glb.Assertf(amount >= target.MinimumTopUp, "sequencer %s takes top-ups of at least %s, %s requested",
		target.ID.StringShort(), util.Prox(target.MinimumTopUp), util.Prox(amount))
	glb.Assertf(target.HasRoomFor(amount), "sequencer %s does not take %s: its frozen coverage %s leaves no room under its max_frozen bound",
		target.ID.StringShort(), util.Prox(amount), util.Prox(target.FrozenCoverage))
	glb.Assertf(d.view.AdvanceShare <= target.ShareLeft,
		"the delegation's pinned share %d is above what sequencer %s now leaves (%d): the request would be refused",
		d.view.AdvanceShare, target.ID.StringShort(), target.ShareLeft)

	txb := txbuildercore.New(0)
	consumedBytes := make([][]byte, 0, len(walletOutputs))
	ts := askStopTimestamp()
	for i, in := range walletOutputs {
		b := in.Output.Bytes()
		txb.ConsumeOutput(b, in.ID)
		consumedBytes = append(consumedBytes, b)
		ts = base.MaximumTime(ts, in.Timestamp())
		if i == 0 {
			txb.PutSignatureUnlock(0)
		} else {
			glb.AssertNoError(txb.PutUnlockReference(byte(i), ledger.ConstraintIndexLock, 0))
		}
	}
	// The top-up request (code 4, sequencer/txbuilder_seq/commands.md) is a tag-along to
	// the delegation's target whose whole balance is the amount added; there is no fee.
	// Element 3 holds only the request code; element 4 is the guarantor
	// ensureTopUpDelegation naming the delegation, which makes a target taking the
	// request deliver all of it into that delegation. The sender is the wallet signing
	// this transaction, and the delegate lock accepts a top-up only from the master.
	extra, err := lib.NewEnsureTopUpDelegationConstraint(d.view.ChainID)
	glb.AssertNoError(err)
	reqOut, err := lib.NewSequencerRequestOutput(amount, d.view.Target, walletHolderID, txbuilder_seq.RequestCodeTopUpDelegation, nil, extra)
	glb.AssertNoError(err)
	txb.ProduceOutput(reqOut.Bytes())
	if sumIn > amount {
		remainderOut, err := txbuildercore.NewSigLockOutput(lib, sumIn-amount, walletHolderID)
		glb.AssertNoError(err)
		txb.ProduceOutput(remainderOut.Bytes())
	}
	unfreeze := d.view.UnfreezeSlot(consts)
	glb.Infof("the target adds %s in place and prepays the advance on it; the freeze runs on until slot %d, share %d promille",
		util.Prox(amount), unfreeze, d.view.AdvanceShare)
	glb.Infof("the sequencer has %d slots to take the request; if it does not, reclaim it with `proxi node compact` within the next %d slots",
		consts.TagAlongSlots, consts.TagAlongReclaimSlots-consts.TagAlongSlots)
	if !glb.YesNoPrompt(fmt.Sprintf("ask sequencer %s to add %s to delegation %s?", target.ID.String(), glb.ProxAndMotes(amount), d.view.ChainID.String()), true) {
		glb.Infof("exit")
		os.Exit(0)
	}
	// Stamp + sign AFTER the prompt so the timestamp reflects the moment of
	// submission rather than the moment we offered the prompt.
	ts = base.MaximumTime(ts, askStopTimestamp())
	glb.SetTimestamp(txb, ts)
	txb.ComputeInputCommitment()
	txb.SignED25519(walletData.PrivateKey)
	txBytes := txb.Bytes()
	txid, err := txbuildercore.TxIDFromBytes(txBytes)
	glb.AssertNoError(err)
	if err := glb.SubmitAndDisplay(txBytes, consumedBytes...); err != nil {
		os.Exit(1)
	}
	glb.TrackTxInclusion(txid, time.Second)
}

// delegateChainWithAdd runs the `delegate chain` builder with --add set, so
// there is exactly one place that composes a master-side delegation transition.
// cmd has no cut flags of its own, so the cut is the wallet profile's.
func delegateChainWithAdd(cmd *cobra.Command, chainID base.ChainID, amount uint64) {
	addAmount = amount
	runDelegationSubmitCmd(cmd, []string{chainID.StringHex()})
}

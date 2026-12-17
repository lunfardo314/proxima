package seq_cmd

import (
	"fmt"
	"os"
	"strconv"
	"time"

	"github.com/lunfardo314/easyfl/easyfl_util"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/proxi/glb"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/smallkv"
	"github.com/spf13/cobra"
)

func initSeqWithdrawCmd() *cobra.Command {
	seqSendCmd := &cobra.Command{
		Use:     "withdraw <amount>",
		Aliases: util.List("send"),
		Short:   `withdraw tokens from sequencer to controller's account or to the the target lock`,
		Args:    cobra.ExactArgs(1),
		Run:     runSeqWithdrawCmd,
	}

	glb.AddFlagTarget(seqSendCmd)

	seqSendCmd.InitDefaultHelpCmd()
	return seqSendCmd
}

func runSeqWithdrawCmd(_ *cobra.Command, args []string) {
	walletData := glb.GetWalletData()
	seqID := sequencerInQuestion()
	glb.Infof("sequencer id (source): %s", seqID.String())

	// The sequencer rejects a withdrawal request from anyone but its
	// controller, so refuse to pay the fee for one that cannot take effect.
	lib := glb.GetTxLibrary()
	walletHolderID := base.HolderIDFromED25519PrivateKey(walletData.PrivateKey)
	seqOut, _, err := glb.GetClient().GetChainOutput(seqID)
	glb.AssertNoError(err)
	glb.Assertf(isControlledBy(lib, seqOut, walletHolderID),
		"sequencer %s is not controlled by this wallet (%s)", seqID.String(), ledger.SigLock(walletHolderID).String())

	glb.Infof("wallet account is: %s", walletData.Account.String())
	targetLock := glb.MustGetTarget()
	// The sequencer builds the withdrawal output with the requested lock, so a
	// chain target would become a chainLock output, which proxi never produces.
	_, isSig := targetLock.(ledger.SigLock)
	glb.Assertf(isSig, "withdraw target must be a wallet address (sigLock), got %s: proxi does not produce chainLock outputs", targetLock.Name())

	amount, err := strconv.ParseUint(args[0], 10, 64)
	glb.AssertNoError(err)

	glb.Infof("amount: %s", glb.ProxAndMotes(amount))

	// The sequencer refuses for good a withdrawal below its minimum or whose
	// output would be below its storage deposit: do not pay the fee for a
	// request never honoured.
	glb.Assertf(amount >= txbuilder_seq.MinimumAmountToRequestFromSequencer,
		"amount %s is below the minimum %s the sequencer accepts for a withdrawal",
		util.Prox(amount), util.Prox(txbuilder_seq.MinimumAmountToRequestFromSequencer))
	withdrawProbe, err := txbuildercore.NewSigLockOutput(lib, amount, base.HolderID(targetLock.(ledger.SigLock)))
	glb.AssertNoError(err)
	minDeposit, err := glb.GetClient().MinStorageDeposit(withdrawProbe)
	glb.AssertNoError(err)
	glb.Assertf(amount >= minDeposit,
		"amount %s is below the storage deposit %s of the withdrawal output: the sequencer would refuse the request",
		util.Prox(amount), util.Prox(minDeposit))

	// Get the minimum tag-along fee from the sequencer.
	fee, err := glb.GetRequiredTagAlongFee(seqID)
	if err != nil {
		glb.Infof("error getting tag-along fee: %s", err)
		return
	}
	glb.Verbosef("tag-along fee: %s", util.Prox(fee))

	ts := glb.GetLedgerTimeNow()
	if ts.IsSlotBoundary() {
		ts = ts.AddTicks(12)
	}

	// Pull wallet inputs (all sigLock-controlled outputs).
	clnt := glb.GetClient()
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

	// Compose the withdraw sequencer-request output (code 1, sequencer/txbuilder_seq/commands.md).
	// The request is itself the tag-along that pays the fee and pulls this transaction into
	// the sequencer's past cone, so there is no separate fee output. Its sender is the
	// wallet, the key signing this transaction, as the tagAlong lock requires; the
	// sequencer acts on it only when that is its controller. Payload at element 3: the
	// amount as a big-endian uint64 without leading zeros, and the target lock's source.
	params := smallkv.New()
	params.Set(txbuilder_seq.FieldWithdrawAmount, easyfl_util.TrimmedLeadingZeroUint64(amount))
	params.Set(txbuilder_seq.FieldWithdrawTarget, []byte(targetLock.Source()))
	fee += glb.DustChange(amountInWallet, fee, walletHolderID, "the request's fee")
	reqOut, err := lib.NewSequencerRequestOutput(
		fee,
		seqID,
		walletHolderID,
		txbuilder_seq.RequestCodeWithdrawFromSeq,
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

	prompt := fmt.Sprintf("\nwithdraw %s from sequencer %s?", glb.ProxAndMotes(amount), seqID.String())
	if !glb.YesNoPrompt(prompt, true, glb.BypassYesNoPrompt()) {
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

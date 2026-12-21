package glb

import (
	"fmt"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/util"
)

// ProxAndMotes renders an amount the user typed in motes, as PROX and in motes,
// so a prompt shows both the unit of the input and what it means.
func ProxAndMotes(motes uint64) string {
	return fmt.Sprintf("%s (%s motes)", util.Prox(motes), util.Th(motes, ","))
}

// DustChange returns the change in - out when, returned to holder as its own sigLock
// output, it would hold less than that output's storage deposit, which the node rejects;
// otherwise 0. The caller adds what it returns to an output the transaction produces
// anyway, named by where in the message telling the user, and does so before it checks
// the amounts and asks the user to confirm them.
func DustChange(in, out uint64, holder base.HolderID, where string) uint64 {
	if in <= out {
		return 0
	}
	change := in - out
	o, err := txbuildercore.NewSigLockOutput(GetTxLibrary(), change, holder)
	AssertNoError(err)
	deposit, err := GetClient().MinStorageDeposit(o)
	AssertNoError(err)
	if change >= deposit {
		return 0
	}
	Infof("the change %s is under the storage deposit of an output of its own: it is added to %s", util.Prox(change), where)
	return change
}

// SumBalances is the token balance the outputs hold together.
func SumBalances(outs []*ledger.OutputWithID) (sum uint64) {
	for _, o := range outs {
		sum += o.Output.TokenBalance()
	}
	return
}

// TakeOutputs returns the first outputs that together hold at least need, or all of them
// when they do not, and the sum they hold.
func TakeOutputs(outs []*ledger.OutputWithID, need uint64) (taken []*ledger.OutputWithID, sum uint64) {
	for i, o := range outs {
		if sum >= need {
			return outs[:i], sum
		}
		sum += o.Output.TokenBalance()
	}
	return outs, sum
}

// chainOriginInputs selects the outputs funding a new chain of amount and the fee.
// Amount 0 stands for everything the outputs hold above the fee.
func chainOriginInputs(outs []*ledger.OutputWithID, amount, fee uint64) (inps []*ledger.OutputWithID, onChainAmount, sum uint64, err error) {
	total := SumBalances(outs)
	if total <= fee || amount > total-fee {
		return nil, 0, 0, fmt.Errorf("not enough source balance %s for %s on the chain and the fee %s", util.Prox(total), util.Prox(amount), util.Prox(fee))
	}
	if amount == 0 {
		amount = total - fee
	}
	inps, sum = TakeOutputs(outs, amount+fee)
	return inps, amount, sum, nil
}

// FundChainOrigin selects the wallet outputs funding a new chain controlled by target, and
// returns them with the final on-chain amount and tag-along fee. Amount 0 puts everything
// the wallet can transfer on the chain. Change under its storage deposit goes into the chain
// when it is the wallet's own, otherwise into the fee: it is not the target's to receive.
func FundChainOrigin(wallet WalletData, target ledger.Lock, amount, fee uint64) (inps []*ledger.OutputWithID, onChainAmount, tagAlongFee uint64) {
	outs, lrbid, _, err := GetClient().GetTransferableOutputs(wallet.Account)
	AssertNoError(err)
	inps, amount, sum, err := chainOriginInputs(outs, amount, fee)
	AssertNoError(err)
	PrintLRB(lrbid)
	if target == ledger.Lock(wallet.Account) {
		amount += DustChange(sum, amount+fee, base.HolderID(wallet.Account), "the new chain")
	} else {
		fee += DustChange(sum, amount+fee, base.HolderID(wallet.Account), "the tag-along fee")
	}
	return inps, amount, fee
}

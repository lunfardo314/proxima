package glb

import (
	"fmt"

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
// anyway, named by where in the message telling the user.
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

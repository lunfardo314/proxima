package transaction

import (
	"bytes"
	"fmt"

	"github.com/lunfardo314/proxima/ledger"
)

// StemIndexValuesFromSlot is the first slot whose transactions a node checks with
// CheckStemIndexValues. Earlier history is not re-checked.
var StemIndexValuesFromSlot uint32 = 545300

// CheckStemIndexValues refuses a branch whose stem output is not indexed under exactly the reserved
// StemAccountID. The stem lock does not look at the index values, while every reader of a committed
// state finds the stem by that index entry and asserts there is exactly one, so a branch without it
// would stop the nodes reading its state. validateOutputs is the other half of the rule: it keeps
// the reserved value off every other output. Node policy for transactions from
// StemIndexValuesFromSlot, until the ledger enforces it.
func (tx *Transaction) CheckStemIndexValues() error {
	if tx.Slot() < StemIndexValuesFromSlot || !tx.IsBranchTransaction() {
		return nil
	}
	iv := tx.StemOutput().Output.IndexValues()
	if len(iv) != 1 || !bytes.Equal(iv[0], ledger.StemAccountID) {
		return fmt.Errorf("CheckStemIndexValues: index values of the stem output must be exactly the reserved stem value, got %x", iv)
	}
	return nil
}

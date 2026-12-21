package transaction

import (
	"fmt"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
)

// FrozenCoverageBoundRangeFromSlot is the first slot whose transactions a node checks with
// CheckFrozenCoverageBoundRange (16:50:58 UTC 2026-12-23). Earlier history is not re-checked.
var FrozenCoverageBoundRangeFromSlot uint32 = 560500

// CheckFrozenCoverageBoundRange refuses a transaction producing or consuming an output whose
// frozen-coverage bound, the number of epochs its coverage cells span, is outside
// 0..DelegationMaxFrozenEpochs. Go reads the bound as signed and EasyFL as unsigned, so with the top
// bit set the same cells are no coverage to the Go checks that enforce them and real coverage to the
// EasyFL rules that read them. Consumed outputs are checked because the rules read the coverage of
// the chain predecessor: one produced before the activation slot would still count once after it.
// Every honest builder derives the bound from the cells. The coverage cells themselves are signed on
// purpose: a delegation put on hold carries negative ones. Node policy for transactions from
// FrozenCoverageBoundRangeFromSlot, until the ledger enforces it. Requires the full context.
func (tx *Transaction) CheckFrozenCoverageBoundRange() error {
	if tx.Slot() < FrozenCoverageBoundRangeFromSlot {
		return nil
	}
	maxBound := int64(tx.Library.DelegationMaxFrozenEpochs)
	check := func(side string, idx byte, o *ledger.Output) error {
		if b := o.Amounts().Amount(ledger.AmountIndexFrozenCoverageBound); b < 0 || b > maxBound {
			return fmt.Errorf("CheckFrozenCoverageBoundRange: frozen-coverage bound %d of %s output %d is outside 0..%d",
				uint64(b), side, idx, maxBound)
		}
		return nil
	}
	for i := 0; i < tx.NumInputs(); i++ {
		in, err := tx.ConsumedOutputAt(byte(i))
		if err != nil {
			return err
		}
		if err = check("consumed", byte(i), in.Output); err != nil {
			return err
		}
	}
	var err error
	tx.ForEachProducedOutput(func(idx byte, o *ledger.Output, _ base.OutputID) bool {
		err = check("produced", idx, o)
		return err == nil
	})
	return err
}

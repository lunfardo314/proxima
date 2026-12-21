package glb

import (
	"math"
	"testing"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/stretchr/testify/require"
)

// Funding a new chain: amount 0 means everything above the fee, and an amount the outputs do not
// hold is refused. A wallet holding no more than the fee must be refused too: total - fee would
// wrap around zero, and adding the fee back would hide it from a check of the sum.
func TestChainOriginInputs(t *testing.T) {
	ledger.InitWithTestingLedgerData()
	outs := make([]*ledger.OutputWithID, 0)
	for _, balance := range []uint64{500, 300, 200} {
		outs = append(outs, &ledger.OutputWithID{Output: ledger.NewOutput(func(o *ledger.OutputBuilder) {
			o.WithAmounts(int64(balance)).WithLock(ledger.SigLock{1})
		})})
	}

	// stops at the first outputs covering amount + fee
	inps, amount, sum, err := chainOriginInputs(outs, 600, 50)
	require.NoError(t, err)
	require.Len(t, inps, 2)
	require.EqualValues(t, 600, amount)
	require.EqualValues(t, 800, sum)

	// the maximum
	inps, amount, sum, err = chainOriginInputs(outs, 0, 50)
	require.NoError(t, err)
	require.Len(t, inps, 3)
	require.EqualValues(t, 950, amount)
	require.EqualValues(t, 1000, sum)

	for _, c := range []struct{ amount, fee uint64 }{
		{0, 1000},             // nothing left for the chain
		{0, 1001},             // under the fee
		{951, 50},             // one more than there is
		{math.MaxUint64, 50},  // amount + fee wraps
		{math.MaxUint64, 500}, // same, to a sum the outputs hold
	} {
		_, _, _, err = chainOriginInputs(outs, c.amount, c.fee)
		require.Error(t, err, "amount %d, fee %d", c.amount, c.fee)
	}
	_, _, _, err = chainOriginInputs(nil, 0, 0)
	require.Error(t, err)
}

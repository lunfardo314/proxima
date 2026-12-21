package tests

import (
	"math"
	"slices"
	"testing"

	"github.com/lunfardo314/easyfl/easyfl_util"
	"github.com/lunfardo314/easyfl/tuples"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/stretchr/testify/require"
)

// The stem of a committed state is found by its index entry, which the ledger does not check. A
// branch with anything but the one reserved value there is accepted by the ledger and refused by
// CheckStemIndexValues; the honest branch passes.
func TestBranchStemIndexValues(t *testing.T) {
	s := newU9State(t)
	_, err := s.branch(1, nil, true)
	require.NoError(t, err)

	withStemIndex := func(values [][]byte) func(txb *txbuilder_seq.SeqTxBuilder) {
		return func(txb *txbuilder_seq.SeqTxBuilder) {
			idx := slices.IndexFunc(txb.TxData.OutputBytes, func(data []byte) bool {
				o, err := ledger.OutputFromBytes(data)
				return err == nil && o.Lock().Name() == ledger.StemLockName
			})
			require.GreaterOrEqual(t, idx, 0)
			o, err := ledger.OutputFromBytes(txb.TxData.OutputBytes[idx])
			require.NoError(t, err)
			txb.TxData.OutputBytes[idx] = o.Clone(func(b *ledger.OutputBuilder) {
				b.PutConstraint(ledger.IndexValuesTupleBytes(values), ledger.ConstraintIndexIndexValues)
			}).Bytes()
		}
	}
	other := make([]byte, 32)
	for _, tc := range []struct {
		name   string
		values [][]byte
	}{
		{"missing", nil},
		{"empty value", [][]byte{{}}},
		{"different", [][]byte{other}},
		{"extra", [][]byte{ledger.StemAccountID, other}},
		{"extra empty", [][]byte{ledger.StemAccountID, {}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tx, err := s.branch(2, withStemIndex(tc.values), false)
			require.NoError(t, err, "the ledger itself accepts the branch")
			require.ErrorContains(t, tx.CheckNodePolicy(), "CheckStemIndexValues")

			// below the activation slot the check stays silent
			transaction.StemIndexValuesFromSlot = 3
			defer func() { transaction.StemIndexValuesFromSlot = 0 }()
			require.NoError(t, tx.CheckNodePolicy())
		})
	}
	t.Run("honest", func(t *testing.T) {
		tx, err := s.branch(2, nil, true)
		require.NoError(t, err)
		require.NoError(t, tx.CheckNodePolicy())
		require.Equal(t, tx.StemOutput().ID, s.reader().GetStemOutput().ID)
	})
	// what the check prevents: the state of such a branch has no stem to read
	t.Run("the state of a refused branch", func(t *testing.T) {
		_, err := s.branch(3, withStemIndex(nil), true)
		require.NoError(t, err)
		require.Panics(t, func() { s.reader().GetStemOutput() })
	})
}

// The frozen-coverage bound is read as signed by Go and as unsigned by EasyFL. A sequencer output
// with a bound outside its range is refused by CheckFrozenCoverageBoundRange, whatever the ledger
// makes of it; the largest bound in range is not.
func TestFrozenCoverageBoundRange(t *testing.T) {
	s := newU9State(t)
	_, err := s.branch(1, nil, true)
	require.NoError(t, err)
	maxEpochs := uint64(ledger.L(2).DelegationMaxFrozenEpochs)

	// withBound sets the bound cell of the branch's sequencer output, with one coverage cell after it
	withBound := func(bound, cell uint64) func(txb *txbuilder_seq.SeqTxBuilder) {
		return func(txb *txbuilder_seq.SeqTxBuilder) {
			o, idx := seqOutputOf(t, txb)
			a := tuples.EmptyTupleEditable(256)
			for _, v := range []uint64{o.TokenBalance(), o.Inflation(), bound, cell} {
				a.MustPush(easyfl_util.TrimmedLeadingZeroUint64(v))
			}
			txb.TxData.OutputBytes[idx] = o.Clone(func(b *ledger.OutputBuilder) {
				b.PutConstraint(a.Tuple().Bytes(), ledger.ConstraintIndexAmounts)
			}).Bytes()
		}
	}
	for _, bound := range []uint64{maxEpochs + 1, 256, math.MaxInt64, math.MaxInt64 + 1, math.MaxUint64} {
		tx, _ := s.branch(2, withBound(bound, 0), false)
		require.NotNil(t, tx)
		require.ErrorContains(t, tx.CheckFrozenCoverageBoundRange(), "is outside 0..", "bound %d", bound)
	}
	for _, bound := range []uint64{0, 1, maxEpochs} {
		tx, _ := s.branch(2, withBound(bound, 0), false)
		require.NotNil(t, tx)
		require.NoError(t, tx.CheckFrozenCoverageBoundRange(), "bound %d", bound)
	}
	t.Run("the two readings", func(t *testing.T) {
		// the ledger accepts coverage behind a bound with the top bit set, the policy does not
		tx, err := s.branch(2, withBound(math.MaxInt64+1, 1_000_000), false)
		require.NoError(t, err)
		require.Zero(t, tx.SequencerOutput().Output.FrozenCoverage(0), "Go reads no coverage")
		require.ErrorContains(t, tx.CheckNodePolicy(), "CheckFrozenCoverageBoundRange")

		transaction.FrozenCoverageBoundRangeFromSlot = 3
		defer func() { transaction.FrozenCoverageBoundRangeFromSlot = 0 }()
		require.NoError(t, tx.CheckNodePolicy(), "below the activation slot")
	})
	t.Run("honest", func(t *testing.T) {
		tx, err := s.branch(2, nil, false)
		require.NoError(t, err)
		require.NoError(t, tx.CheckNodePolicy())
	})
	// an output made before the activation slot cannot be spent from it on
	t.Run("spending", func(t *testing.T) {
		transaction.FrozenCoverageBoundRangeFromSlot = 3
		defer func() { transaction.FrozenCoverageBoundRangeFromSlot = 0 }()
		tx, err := s.branch(2, withBound(math.MaxInt64+1, 0), true)
		require.NoError(t, err)
		require.NoError(t, tx.CheckNodePolicy())

		tx, err = s.branch(3, nil, false)
		require.NoError(t, err, "the ledger itself accepts the spending")
		require.ErrorContains(t, tx.CheckNodePolicy(), "of consumed output 0 is outside")
	})
}

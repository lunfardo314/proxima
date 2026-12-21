package v3

import (
	"testing"
	"time"

	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/util/set"
	"github.com/stretchr/testify/require"
)

// knowsAllReader is a state which knows every transaction and holds no output: all are consumed.
type knowsAllReader struct{ multistate.IndexedStateReader }

func (knowsAllReader) KnowsCommittedTransaction(base.TransactionID) bool { return true }
func (knowsAllReader) HasUTXO(base.OutputID) bool                        { return false }

// TestIsConsumedInThePastPathUnknownTip asks about a tip which is not among the own milestones: one
// found in the latest reliable branch, or purged while the state was read. The answer comes from the
// state, and is remembered only for a tip still on record.
func TestIsConsumedInThePastPathUnknownTip(t *testing.T) {
	own := vertex.WrapTxID(base.RandomTransactionID(true, 1, base.T(1, 10)))
	other := vertex.WrapTxID(base.RandomTransactionID(true, 1, base.T(1, 20)))
	seq := &Sequencer{ownMilestones: map[*vertex.WrappedTx]outputsWithTime{
		own: {consumed: set.New[base.OutputID](), since: time.Now()},
	}}
	oid := base.MustNewOutputID(base.RandomTransactionID(false, 1, base.T(1, 5)), 0)
	rdr := func() multistate.SugaredStateReader { return multistate.MakeSugared(knowsAllReader{}) }

	require.True(t, seq.IsConsumedInThePastPath(oid, other, rdr))
	require.NotContains(t, seq.ownMilestones, other)
	require.True(t, seq.IsConsumedInThePastPath(oid, own, rdr))
	require.True(t, seq.ownMilestones[own].consumed.Contains(oid))
}

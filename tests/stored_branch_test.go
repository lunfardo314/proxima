package tests

import (
	"testing"
	"time"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/memdag"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/stretchr/testify/require"
)

// TestStoredBranchStaysStored checks that attaching a stored branch once more is idempotent: the branch
// stays stored with the same coverage, and a milestone M on a branch B built on it becomes Good.
func TestStoredBranchStaysStored(t *testing.T) {
	// short memDAG TTL, to keep the test short
	t.Cleanup(memdag.SetGCTuningForTesting(50000, 24, 3))
	s := newLateDependencySetup(t)
	branches := s.wrk.Branches()
	s.wrk.AddPulledTransaction(s.p.ID())
	s.wrk.AddPulledTransaction(s.m.ID())

	predID, ok := branches.Get(s.b).PredecessorBranchID()
	require.True(t, ok)
	require.False(t, branches.IsPending(predID))
	txBytes := s.wrk.GetTxBytes(&predID)
	require.NotEmpty(t, txBytes)
	pred, err := transaction.ParseWithPartialValidation(txBytes)
	require.NoError(t, err)

	coverage := s.wrk.GetVertex(predID).GetLedgerCoverageP()
	require.NotNil(t, coverage)

	predKind := func() string {
		if vid := s.wrk.GetVertex(predID); vid != nil {
			return vid.KindString()
		}
		return "none"
	}

	s.deliverMilestones(t)
	require.Eventually(t, func() bool { return predKind() == "detached" },
		12*ledger.SlotDuration(), ledger.TickDuration(), "the stored branch is not detached")
	require.True(t, branches.IsPending(s.b))

	attacher.AttachTransaction(pred, s.wrk)
	require.Eventually(t, func() bool { return predKind() == "vertex" },
		2*ledger.SlotDuration(), time.Millisecond, "the stored branch is not attached again")
	require.Eventually(t, func() bool {
		vid := s.wrk.GetVertex(predID)
		return vid != nil && vid.GetTxStatus() == vertex.Good && vid.FlagsUp(vertex.FlagVertexTxAttachmentFinished)
	}, 5*ledger.SlotDuration(), time.Millisecond, "the second attachment does not finish")
	require.False(t, branches.IsPending(predID), "a stored branch must stay stored")
	require.Equal(t, *coverage, *s.wrk.GetVertex(predID).GetLedgerCoverageP())
	require.True(t, branches.IsPending(s.b))

	s.uReleased.Store(true)
	require.Eventually(t, func() bool {
		st, err := s.status(s.m)
		require.NoError(t, err)
		return st == vertex.Good
	}, 10*ledger.SlotDuration(), ledger.TickDuration(), "M is not attached")
	require.False(t, s.env.IsShuttingDown())
}

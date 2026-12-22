package vertex

import (
	"context"
	"errors"
	"testing"

	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/stretchr/testify/require"
)

// shutdownRecorder is a node global that records a graceful-shutdown request instead of stopping the
// process, so a test can check that none was made.
type shutdownRecorder struct {
	*global.Global
	reasons []string
}

func (l *shutdownRecorder) GracefulShutdown(reason string) {
	l.reasons = append(l.reasons, reason)
}

// TestMissingBaselineStateNoVerdict checks that the past-cone checks reading the baseline state
// (CheckConflicts, CheckAndClean, CoverageDeltaRaw) do not dereference a missing state and do not stop
// the node: each returns ErrBaselineStateNotAvailable, which the attacher treats as no verdict on the
// transaction. A missing baseline state is reached when the resolved baseline is a losing branch that
// left the branch cache before a milestone on it finished; the state is missing on this node only, so
// the node must not stop — it can still follow the branches other nodes hold.
func TestMissingBaselineStateNoVerdict(t *testing.T) {
	tipTxID := base.RandomTransactionID(true, 5, base.T(1010, 50))
	branchID := base.RandomTransactionID(true, 2, base.T(1000, 0))
	noState := func(base.TransactionID) multistate.StateReader { return nil }

	requireNoVerdict := func(name string, run func(pc *PastCone) error) {
		node := &shutdownRecorder{Global: global.NewDefault()}
		pc := NewPastCone(node, WrapTxID(tipTxID), tipTxID.Timestamp(), "test")
		pc.SetBaseline(&branchID)

		err := run(pc)
		require.True(t, errors.Is(err, ErrBaselineStateNotAvailable), "%s: unexpected error %v", name, err)
		require.Contains(t, err.Error(), branchID.StringShort(), "%s: the error names the baseline", name)
		require.Empty(t, node.reasons, "%s: the node must not be stopped", name)
	}
	requireNoVerdict("CheckConflicts", func(pc *PastCone) error {
		conflict, err := pc.CheckConflicts(context.Background(), noState)
		require.Nil(t, conflict)
		return err
	})
	requireNoVerdict("CheckAndClean", func(pc *PastCone) error {
		conflict, pending, err := pc.CheckAndClean(context.Background(), noState)
		require.Nil(t, conflict)
		require.Nil(t, pending)
		return err
	})
	requireNoVerdict("CoverageDeltaRaw", func(pc *PastCone) error {
		_, err := pc.CoverageDeltaRaw(context.Background(), noState)
		return err
	})
}

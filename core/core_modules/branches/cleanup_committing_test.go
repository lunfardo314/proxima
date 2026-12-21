package branches

import (
	"testing"
	"time"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// The cleanup drops branches past their TTL, except one being committed: the commit runs outside the
// lock and writes the new root into the entry when it ends.
func TestCleanupKeepsCommittingBranch(t *testing.T) {
	ledger.InitWithTestingLedgerData()
	t.Cleanup(ledger.ResetForTesting)

	committing := base.RandomTransactionID(true, 1, base.T(5, 0))
	idle := base.RandomTransactionID(true, 1, base.T(6, 0))
	b := &Branches{
		m:          map[base.TransactionID]cachedBranchData{committing: {}, idle: {}}, // last active long ago
		pending:    map[base.TransactionID]*PendingBranchCommit{},
		committing: map[base.TransactionID]chan struct{}{committing: make(chan struct{})},
	}
	require.Greater(t, time.Since(b.m[idle].lastActive), time.Hour)
	b._cleanupBranches()
	require.Contains(t, b.m, committing)
	require.NotContains(t, b.m, idle)
}

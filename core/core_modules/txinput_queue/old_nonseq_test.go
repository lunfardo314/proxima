package txinput_queue

import (
	"testing"
	"time"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/utxodb"
	"github.com/stretchr/testify/require"
)

// TestOldNonSequencerDropped: an unsolicited non-sequencer transaction more than about a day old is
// neither stored nor gossiped, since each past day would open a txstore of its own. It
// passes when pulled, and one an hour old passes unsolicited.
func TestOldNonSequencerDropped(t *testing.T) {
	for _, tt := range []struct {
		name          string
		age           time.Duration
		pulled, store bool
	}{
		{"old", 48 * time.Hour, false, false},
		{"old, pulled", 48 * time.Hour, true, true},
		{"recent", time.Hour, false, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			privKey := ledger.InitWithTestingLedgerData()
			t.Cleanup(ledger.ResetForTesting)
			u := utxodb.NewUTXODB(privKey, true)
			_, _, addr := u.GenerateAddress(1)
			txBytes, err := u.MakeTransactionFromFaucet(addr)
			require.NoError(t, err)
			tx, err := transaction.Parse(txBytes)
			require.NoError(t, err)

			// the same ledger with an earlier genesis: its clock is ahead, so the transaction has aged
			ledger.ResetForTesting()
			ledger.InitWithTestingLedgerData(func(par *ledger.InitParameters) {
				par.GenesisTimeUnix -= uint32(tt.age / time.Second)
			})

			env := &forgedCopyTestEnvironment{}
			q := newForgedCopyTestQueue(env)
			if tt.pulled {
				q.AddPulledTransaction(tx.ID())
			}
			q.fromPeer(peerInput(txBytes, tx.ID(), "peer"))
			require.Equal(t, tt.store, len(env.persisted) == 1)
		})
	}
}

// TestMiningSenderNotRecorded: a mining transaction passes the pace gate and leaves no record of its
// signer. A signer on record is not looked up in the latest reliable branch, so a record would admit
// the other transactions of a key the ledger does not know.
func TestMiningSenderNotRecorded(t *testing.T) {
	tx, _ := loadMineTransitFixture(t)
	q := &TxInputQueue{
		environment: &forgedCopyTestEnvironment{},
		txSenders:   make(map[base.HolderID]*seenTimestamps),
		seqSenders:  make(map[base.ChainID]*seenTimestamps),
		checkNonSeq: true,
	}
	require.True(t, q.checkSenderPace(tx))
	require.True(t, q.checkSenderPace(tx), "a miner may improve its solution in the same slot")
	require.Empty(t, q.txSenders)
}

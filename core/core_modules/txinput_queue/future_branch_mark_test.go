package txinput_queue

import (
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/txmetadata"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/utxodb"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util/ingate"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/require"
)

// highWaterTestEnvironment records the branch slot the input queue reports as heard from
// peers, and whether the transaction was persisted and relayed. Attachment is left to a
// clock wait that never completes: the test is about what happens before attachment.
type highWaterTestEnvironment struct {
	gossipTestEnvironment
	recordedBranchSlot uint32
}

func (*highWaterTestEnvironment) LogTx(time.Time, string, ...base.TransactionID) {}
func (*highWaterTestEnvironment) WarnTopicf(string, int, string, ...any)         {}
func (*highWaterTestEnvironment) Tracef(string, string, ...any)                  {}
func (*highWaterTestEnvironment) DecCounter(string)                              {}
func (*highWaterTestEnvironment) MaxConcurrentAttachers() int                    { return 100 }
func (*highWaterTestEnvironment) GetLatestReliableBranch() *multistate.BranchData {
	return nil
}
func (*highWaterTestEnvironment) LRBStateReader() multistate.IndexedStateReader { return nil }
func (*highWaterTestEnvironment) GetVertex(base.TransactionID) *vertex.WrappedTx  { return nil }
func (*highWaterTestEnvironment) ClockCatchUpWithLedgerTime(base.LedgerTime) bool { return false }
func (*highWaterTestEnvironment) AttachFun() func(*transaction.Transaction, ...attacher.AttachTxOption) {
	return func(*transaction.Transaction, ...attacher.AttachTxOption) {}
}
func (e *highWaterTestEnvironment) RecordBranchSlotFromPeers(slot uint32) {
	if slot > e.recordedBranchSlot {
		e.recordedBranchSlot = slot
	}
}

// TestFutureBranchDoesNotRaisePeerMark checks that a peer branch stamped ahead of the node's clock
// does not move the slot mark of branches heard from peers, which forward sync and the sequencer's
// start read. Nor does a branch of a slot the clock has reached when its signer is not known to
// control its chain: the key here has a chain only in a private ledger copy. That a verified branch
// moves the mark is checked by TestForgedBranchNotStoredRelayedOrMarked.
func TestFutureBranchDoesNotRaisePeerMark(t *testing.T) {
	privKey := ledger.InitWithTestingLedgerData(func(p *ledger.InitParameters) {
		p.GenesisTimeUnix -= 120
	})
	t.Cleanup(ledger.ResetForTesting)
	u := utxodb.NewUTXODB(privKey, true)

	// a fresh key with its own sequencer chain in a private ledger copy
	seqKey, _, attAddr := u.GenerateAddress(77)
	require.NoError(t, u.TokensFromFaucet(attAddr, 20_000*base.PROX))
	origin, err := u.CreateSequencerChainOrigin(seqKey, base.T(ledger.TimeNow().Slot+1, 40))
	require.NoError(t, err)
	stem := u.SugaredStateReader().GetStemOutput()

	nowSlot := ledger.TimeNow().Slot
	branch := func(ts base.LedgerTime) (*transaction.Transaction, []byte) {
		txBytes, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
			SeqName:       "ahead",
			ChainInput:    origin,
			StemInput:     stem,
			Timestamp:     ts,
			SignatureType: base.SignatureTypeED25519,
			PrivateKey:    seqKey,
			PublicKey:     seqKey.Public().(ed25519.PublicKey),
		})
		require.NoError(t, err)
		tx, err := transaction.Parse(txBytes)
		require.NoError(t, err)
		require.True(t, tx.IsBranchTransaction())
		return tx, txBytes
	}
	branchTs := base.T(nowSlot+global.MaxSlotsInTheFuture, 0)
	tx, txBytes := branch(branchTs)

	source, other := peer.ID("peer-a"), peer.ID("peer-b")
	env := &highWaterTestEnvironment{gossipTestEnvironment: gossipTestEnvironment{self: "self", peers: []peer.ID{source, other}}}
	q := &TxInputQueue{
		environment: env,
		inGate:      ingate.New[base.TransactionID](time.Minute, cleanIfExceeds, inGateMaxSize),
		txSenders:   map[base.HolderID]*seenTimestamps{},
		metrics: metrics{
			nonSequencerTxCounter: prometheus.NewCounter(prometheus.CounterOpts{Name: "test_nonsequencer"}),
			gossipedCounter:       prometheus.NewCounter(prometheus.CounterOpts{Name: "test_gossiped"}),
		},
	}
	q.fromPeer(&Input{Cmd: CmdFromPeer, PrefixTxID: tx.ID(), TxBytes: txBytes, FromPeer: source, TxMetaData: &txmetadata.TransactionMetadata{}})

	require.Zero(t, env.recordedBranchSlot, "a branch past the node's clock does not move the peers' mark")

	// a branch of a slot the clock has reached, from a key controlling no chain this node knows
	nextTs := base.T(origin.ID.Slot()+1, 0)
	tx, txBytes = branch(nextTs)
	deadline := time.Now().Add(3 * ledger.SlotDuration())
	for ledger.TimeNow().Slot < nextTs.Slot {
		require.True(t, time.Now().Before(deadline), "clock did not reach slot %d", nextTs.Slot)
		time.Sleep(100 * time.Millisecond)
	}
	q.fromPeer(&Input{Cmd: CmdFromPeer, PrefixTxID: tx.ID(), TxBytes: txBytes, FromPeer: source, TxMetaData: &txmetadata.TransactionMetadata{}})
	require.Zero(t, env.recordedBranchSlot, "an unverified branch does not move the peers' mark")
}

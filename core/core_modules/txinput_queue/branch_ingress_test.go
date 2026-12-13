package txinput_queue

import (
	"crypto/ed25519"
	"fmt"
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

// branchIngressTestEnvironment is a node whose latest reliable branch is a utxodb state at a chosen
// slot. It counts what the input queue persists, relays and attaches, and the peers' branch mark.
// Attachment is emulated: every attached transaction holds an attacher, so the room under the cap
// shrinks with each one, as it does when attachers wait on fabricated inputs until their deadline.
type branchIngressTestEnvironment struct {
	gossipTestEnvironment
	lrb          *multistate.Readable
	lrbSlot      uint32
	freeAtt      int
	persisted    []base.TransactionID
	relayed      []base.TransactionID
	attached     []base.TransactionID
	recordedMark uint32
}

func (*branchIngressTestEnvironment) LogTx(time.Time, string, ...base.TransactionID) {}
func (*branchIngressTestEnvironment) WarnTopicf(string, int, string, ...any)         {}
func (*branchIngressTestEnvironment) Tracef(string, string, ...any)                  {}
func (*branchIngressTestEnvironment) DecCounter(string)                              {}
func (*branchIngressTestEnvironment) GetVertex(base.TransactionID) *vertex.WrappedTx  { return nil }
func (*branchIngressTestEnvironment) ClockCatchUpWithLedgerTime(base.LedgerTime) bool { return false }

// MaxConcurrentAttachers shrinks by one for every attached transaction, since the real attacher count
// stays 0 in a unit test; branchAttacherHeadroom is taken off so that freeAtt is the room left for a
// branch.
func (e *branchIngressTestEnvironment) MaxConcurrentAttachers() int {
	return e.freeAtt - len(e.attached) - branchAttacherHeadroom
}
func (e *branchIngressTestEnvironment) AttachFun() func(*transaction.Transaction, ...attacher.AttachTxOption) {
	return func(tx *transaction.Transaction, _ ...attacher.AttachTxOption) { e.attached = append(e.attached, tx.ID()) }
}
func (e *branchIngressTestEnvironment) MustPersistTxBytes(tx *transaction.Transaction) {
	e.persisted = append(e.persisted, tx.ID())
}
func (e *branchIngressTestEnvironment) GossipTxBytesToPeers(_ []byte, txid base.TransactionID, _ ...peer.ID) {
	e.relayed = append(e.relayed, txid)
}
func (e *branchIngressTestEnvironment) RecordBranchSlotFromPeers(slot uint32) {
	e.recordedMark = max(e.recordedMark, slot)
}
func (e *branchIngressTestEnvironment) GetLatestReliableBranch() *multistate.BranchData {
	if e.lrb == nil {
		return nil
	}
	return &multistate.BranchData{Stem: &ledger.OutputWithID{ID: base.MustNewOutputID(base.RandomTransactionID(true, 0, base.T(e.lrbSlot, 0)), 0)}}
}
func (e *branchIngressTestEnvironment) LRBStateReader() multistate.IndexedStateReader {
	if e.lrb == nil {
		return nil
	}
	return e.lrb
}

// branchIngressSetup is one honest sequencer, the bootstrap chain of a utxodb whose state is the
// node's LRB, and one attacker: a throwaway key with a sequencer chain on a private ledger copy, so
// its chain is unknown to the node. Branches are stamped in the slot after the attacker's origin, once
// the clock has reached it.
type branchIngressSetup struct {
	t          *testing.T
	env        *branchIngressTestEnvironment
	q          *TxInputQueue
	now        uint32
	honestKey  ed25519.PrivateKey
	honestPred *ledger.OutputWithChainID
	honestStem *ledger.OutputWithID
	forgerKey  ed25519.PrivateKey
	forgerPred *ledger.OutputWithChainID
	forgerStem *ledger.OutputWithID
}

func newBranchIngressSetup(t *testing.T, lagSlots uint32) *branchIngressSetup {
	privKey := ledger.InitWithTestingLedgerData(func(p *ledger.InitParameters) {
		p.GenesisTimeUnix -= 120
	})
	t.Cleanup(ledger.ResetForTesting)

	u := utxodb.NewUTXODB(privKey, true)
	chainIn, err := u.SugaredStateReader().GetChainOutputWithChainID(*u.GenesisChainID())
	require.NoError(t, err)

	private := utxodb.NewUTXODB(privKey, true)
	forgerKey, _, forgerAddr := private.GenerateAddress(77)
	require.NoError(t, private.TokensFromFaucet(forgerAddr, 20_000*base.PROX))
	// the faucet stamps its output by the clock: the origin goes a few ticks later, outside the zones
	// around a branch where a sequencer transaction is refused, and the branches into the next slot
	originTs := ledger.TimeNow().AddTicks(int(ledger.L(0).TransactionPace) + 1)
	lib := ledger.L(0)
	if originTs.Tick <= lib.PostBranchConsolidationTicks || originTs.Tick > byte(lib.TicksPerSlot-1)-lib.PreBranchConsolidationTicks {
		originTs = base.T(originTs.Slot+1, lib.PostBranchConsolidationTicks+1)
	}
	forgerOrigin, err := private.CreateSequencerChainOrigin(forgerKey, originTs)
	require.NoError(t, err)

	now := forgerOrigin.ID.Slot() + 1
	deadline := time.Now().Add(3 * ledger.SlotDuration())
	for ledger.TimeNow().Slot < now {
		require.True(t, time.Now().Before(deadline), "clock did not reach slot %d", now)
		time.Sleep(100 * time.Millisecond)
	}
	env := &branchIngressTestEnvironment{
		gossipTestEnvironment: gossipTestEnvironment{self: "self"},
		lrb:                   u.StateReader(),
		lrbSlot:               now - lagSlots,
		freeAtt:               30,
	}
	return &branchIngressSetup{
		t:          t,
		env:        env,
		q:          newBranchIngressQueue(env),
		now:        now,
		honestKey:  privKey,
		honestPred: &chainIn,
		honestStem: u.SugaredStateReader().GetStemOutput(),
		forgerKey:  forgerKey,
		forgerPred: forgerOrigin,
		forgerStem: private.SugaredStateReader().GetStemOutput(),
	}
}

// newBranchIngressQueue is the input queue as New makes it, without the background loops.
func newBranchIngressQueue(env environment) *TxInputQueue {
	return &TxInputQueue{
		environment:   env,
		inGate:        ingate.New[base.TransactionID](time.Minute, cleanIfExceeds, inGateMaxSize),
		txSenders:     map[base.HolderID]*seenTimestamps{},
		seqSenders:    map[base.ChainID]*seenTimestamps{},
		seqAdmitted:   map[base.TransactionID]base.ChainID{},
		mineSolutions: map[string]uint32{},
		mineOutputs:   map[base.OutputID][]byte{},
		mineBest:      map[base.OutputID][]byte{},
		branchesSeen:  map[chainSlot]struct{}{},
		metrics: metrics{
			nonSequencerTxCounter: prometheus.NewCounter(prometheus.CounterOpts{Name: "test_nonsequencer"}),
			gossipedCounter:       prometheus.NewCounter(prometheus.CounterOpts{Name: "test_gossiped"}),
		},
	}
}

// seqTx builds a sequencer transaction on pred; with a stem it is a branch. name makes the bytes, and
// so the ID, differ between otherwise equal transactions.
func (s *branchIngressSetup) seqTx(key ed25519.PrivateKey, pred *ledger.OutputWithChainID, stem *ledger.OutputWithID, ts base.LedgerTime, name string) *transaction.Transaction {
	txBytes, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
		SeqName:       name,
		ChainInput:    pred,
		StemInput:     stem,
		Timestamp:     ts,
		SignatureType: base.SignatureTypeED25519,
		PrivateKey:    key,
		PublicKey:     key.Public().(ed25519.PublicKey),
	})
	require.NoError(s.t, err)
	tx, err := transaction.Parse(txBytes)
	require.NoError(s.t, err)
	// parses the sequencer data, as the input queue does before its gates
	require.NoError(s.t, tx.ValidatePartialContext(true))
	return tx
}

func (s *branchIngressSetup) honestBranch(name string) *transaction.Transaction {
	return s.seqTx(s.honestKey, s.honestPred, s.honestStem, base.T(s.now, 0), name)
}

func (s *branchIngressSetup) forgedBranch(name string) *transaction.Transaction {
	return s.seqTx(s.forgerKey, s.forgerPred, s.forgerStem, base.T(s.now, 0), name)
}

func (s *branchIngressSetup) receive(tx *transaction.Transaction) {
	s.q.fromPeer(&Input{Cmd: CmdFromPeer, PrefixTxID: tx.ID(), TxBytes: tx.Bytes(), FromPeer: "peer-a", TxMetaData: &txmetadata.TransactionMetadata{}})
}

// TestForgedBranchNotStoredRelayedOrMarked checks the unsolicited branch from a key that controls no
// chain this node knows. Partial validation reads no input, so such a branch on a fabricated chain
// costs its sender nothing; it must not reach the txstore, the dagstores, the peers or the peers'
// branch mark, nor hold an attacher. An honest branch arriving before its predecessor milestone still
// passes: its chain's output in the LRB is under the signer's key.
func TestForgedBranchNotStoredRelayedOrMarked(t *testing.T) {
	s := newBranchIngressSetup(t, 0)

	forged := s.forgedBranch("forged")
	s.receive(forged)
	require.NotContains(t, s.env.persisted, forged.ID(), "forged branch is not stored")
	require.False(t, s.env.pushed, "nor pushed to the dagstores")
	require.Empty(t, s.env.relayed, "nor relayed")
	require.Zero(t, s.env.recordedMark, "nor recorded as the peers' branch slot")
	require.Empty(t, s.env.attached, "nor attached")

	// a forged branch is forgotten, so a milestone needing it can still pull it
	s.q.inGate.AddPulled(forged.ID())
	s.receive(forged)
	require.Contains(t, s.env.persisted, forged.ID(), "a pulled branch always passes")

	// the honest predecessor is the chain's last milestone of the previous slot, in neither the LRB nor
	// the memDAG yet
	milestone := s.seqTx(s.honestKey, s.honestPred, nil, base.T(s.now-1, 10), "honest")
	seqOut := milestone.SequencerOutput()
	pred, ok := ledger.AsOutputWithChainID(seqOut.Output, seqOut.ID)
	require.True(t, ok)
	honest := s.seqTx(s.honestKey, &pred, s.honestStem, base.T(s.now, 0), "honest")
	s.receive(honest)
	require.Contains(t, s.env.persisted, honest.ID(), "honest branch is stored")
	require.Equal(t, []base.TransactionID{honest.ID()}, s.env.relayed, "and relayed")
	require.Equal(t, s.now, s.env.recordedMark, "and marks the peers' slot")
	require.Contains(t, s.env.attached, honest.ID(), "and attached")
}

// TestForgedBranchDoesNotBlockStalledRestart is R-1 of the upgrade 9 recheck. In a stalled network
// (the node's LRB more than BootstrapLRBLagSlots behind the clock) a forged branch stamped in the
// current slot used to set the peers' branch mark, and every starting sequencer then waited for a
// catch-up that could never come. The node now lets one unverified branch per slot attach, since it
// may be the one it needs to catch up, but neither relays it nor records its slot.
func TestForgedBranchDoesNotBlockStalledRestart(t *testing.T) {
	s := newBranchIngressSetup(t, global.BootstrapLRBLagSlots+1)

	first, second := s.forgedBranch("forged-1"), s.forgedBranch("forged-2")
	s.receive(first)
	s.receive(second)
	require.Zero(t, s.env.recordedMark, "the peers' mark stays: a sequencer starting now is not held back")
	require.Empty(t, s.env.relayed, "an unverified branch is not relayed")
	require.Equal(t, []base.TransactionID{first.ID()}, s.env.attached, "one unverified branch per slot attaches while lagging")
	require.Equal(t, []base.TransactionID{first.ID()}, s.env.persisted, "and only that one is stored")
}

// TestOneBranchPerChainPerSlot checks that a sequencer's own key buys it one unsolicited branch per
// slot. The key holder can sign any number of distinct branches of one slot (a changed name, another
// nonce of the VRF proof), each costing every node storage, gossip and an attacher. The first is
// admitted and the rest are dropped; one a milestone needs is pulled and passes.
func TestOneBranchPerChainPerSlot(t *testing.T) {
	s := newBranchIngressSetup(t, 0)

	var copies []*transaction.Transaction
	for i := range 5 {
		copies = append(copies, s.honestBranch(fmt.Sprintf("copy-%d", i)))
	}
	for _, tx := range copies {
		s.receive(tx)
	}
	require.Equal(t, []base.TransactionID{copies[0].ID()}, s.env.persisted, "only the first branch of the chain in the slot is stored")
	require.Equal(t, []base.TransactionID{copies[0].ID()}, s.env.relayed, "and relayed")

	s.q.inGate.AddPulled(copies[3].ID())
	s.receive(copies[3])
	require.Contains(t, s.env.persisted, copies[3].ID(), "a pulled copy passes")
}

// TestForgedBranchBurstDoesNotStarveHonestBranch checks the attacher cap at a slot boundary. Live nodes
// keep a few tens of attachers of room under the cap there, and an attacher of a branch on fabricated
// inputs waits until its deadline, so a burst of forged branches used to fill the room and the honest
// branch arriving after it was dropped. Forged branches no longer attach, and a branch of a chain
// holding the branching minimum is admitted above the cap.
func TestForgedBranchBurstDoesNotStarveHonestBranch(t *testing.T) {
	s := newBranchIngressSetup(t, 0)

	for i := range 40 {
		s.receive(s.forgedBranch(fmt.Sprintf("burst-%d", i)))
	}
	honest := s.honestBranch("honest")
	s.receive(honest)
	require.Contains(t, s.env.attached, honest.ID(), "the honest branch attaches after the burst")
}

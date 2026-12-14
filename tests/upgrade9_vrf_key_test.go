package tests

import (
	"crypto/ed25519"
	"testing"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/proxima/examples/exhelp"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util"
	"github.com/lunfardo314/proxima/util/testutil"
	"github.com/stretchr/testify/require"
)

// TestUpgrade9VRFKeySetOnlyToSignersKey checks where a chain's VRF key (element 3 of the sequencer
// extension) is set: on an origin and in a first slot of a period, and only to the public key of the
// transaction's signer, which proves the chain holds it. The VRF message of a branch does not name
// the chain, so a chain recording another sequencer's public key could copy that sequencer's branch
// proofs and take its draws. A key held by someone else than the signer is refused even when it is
// the new controller's: that controller sets it itself at its first first slot of a period.
func TestUpgrade9VRFKeySetOnlyToSignersKey(t *testing.T) {
	s := newU9State(t)
	for slot := uint32(1); slot < ledger.CapitalPeriodSlots; slot++ {
		_, err := s.branch(slot, nil, true)
		require.NoError(t, err)
	}
	victimPub := testutil.GetTestingPrivateKey(700).Public().(ed25519.PublicKey)
	const msg = "VRF key must be kept or set to the signers key in the first slot of a period"
	expect := func(err error, what string) {
		require.Error(t, err, what)
		require.NoError(t, util.MustErrorWith(err, msg), what)
	}

	t.Run("origin", func(t *testing.T) {
		creator := testutil.GetTestingPrivateKey(701)
		creatorAddr := ledger.SigLockFromED25519PrivateKey(creator)
		server := testutil.GetTestingPrivateKey(702)
		ts := base.T(ledger.CapitalPeriodSlots-1, 40)
		const amount = 50_000 * base.PROX
		origin := func(lock ledger.SigLock, vrfPub ed25519.PublicKey) error {
			in := ledger.NewOutput(func(o *ledger.OutputBuilder) { o.WithAmounts(int64(amount)).WithLock(creatorAddr) })
			txb := exhelp.New()
			_, _, err := txb.ConsumeOutputsNoUnlock(&ledger.OutputWithID{ID: base.MustNewOutputID(base.RandomTransactionID(false, 0, base.T(ts.Slot-1, 10)), 0), Output: in})
			require.NoError(t, err)
			txb.PutSignatureUnlock(0)
			_, err = txb.ProduceOutput(ledger.NewOutput(func(o *ledger.OutputBuilder) {
				o.WithAmounts(int64(amount)).WithLock(lock)
				o.MustPushConstraint(ledger.NewChainOrigin(ts.Slot).Bytes())
				o.MustPushConstraint(ledger.NewSequencerConstraint(0).Bytes())
				o.MustPushConstraint(easyfl.InlineDataBytecode([]byte("{}")))
				o.MustPushConstraint(ledger.SeqExtensionBytecode(nil, vrfPub))
			}))
			require.NoError(t, err)
			txb.SetTimestamp(ts)
			txb.ComputeInputCommitment()
			txb.SignED25519(creator)
			_, err = transaction.ParseAndValidate(txb.Bytes(), txb.LoadInputBytes)
			return err
		}
		expect(origin(creatorAddr, victimPub), "an origin recording a key nobody here holds")
		require.NoError(t, origin(creatorAddr, creator.Public().(ed25519.PublicKey)), "the creator's own key")
		expect(origin(ledger.SigLockFromED25519PrivateKey(server), server.Public().(ed25519.PublicKey)), "controller and VRF key a server's, created by a wallet")
		require.NoError(t, origin(ledger.SigLockFromED25519PrivateKey(server), creator.Public().(ed25519.PublicKey)), "controlled by a server, the creator's key")
	})

	t.Run("window slot change", func(t *testing.T) {
		q := newSeq2(t, s, 703)
		window := uint32(ledger.CapitalPeriodSlots)
		pred := q.pred(base.T(window-1, 50), 30_000*base.PROX)
		_, err := q.build(base.T(window, 30), pred, func(txb *txbuilder_seq.SeqTxBuilder) {
			o, _ := seqOutputOf(t, txb)
			f := ledger.NextSeqCapitalFields(pred, window, o.TokenBalance(), true, 0)
			withExtension(t, txb, ledger.SeqExtensionWithCapitalBytecode(nil, f, victimPub, nil))
		})
		expect(err, "a key change to a key the chain does not hold")
	})
}

// TestUpgrade9BuilderSeesVRFKeyChange checks SeqTxBuilder.ChangesVRFKey, which the sequencer reads to
// score a branch moving the chain's VRF key with lottery capital 0, the capital such a branch records:
// scored with its predecessor's capital it would look eligible to the sequencer and be refused by the
// ledger. The key moves only in the first slot of a period and only when it differs from the signer's.
func TestUpgrade9BuilderSeesVRFKeyChange(t *testing.T) {
	s := newU9State(t)
	for slot := uint32(1); slot < ledger.CapitalPeriodSlots; slot++ {
		_, err := s.branch(slot, nil, true)
		require.NoError(t, err)
	}
	window := uint32(ledger.CapitalPeriodSlots)
	changes := func(q *seq2, ts base.LedgerTime) bool {
		pred := q.pred(base.T(ts.Slot-1, 50), 30_000*base.PROX)
		txb, err := txbuilder_seq.New(txbuilder_seq.Params{
			Timestamp:     ts,
			Predecessor:   pred,
			SignatureType: base.SignatureTypeED25519,
			PrivateKey:    q.key,
			PublicKey:     q.key.Public().(ed25519.PublicKey),
			StateReader:   s.reader(),
			Stem:          q.stem,
		})
		require.NoError(t, err)
		return txb.ChangesVRFKey()
	}
	moved := newSeq2(t, s, 705)
	moved.vrf = moved.other // the chain draws under a key its controller does not hold
	require.True(t, changes(moved, base.T(window, 0)), "first slot of a period: the key moves to the signer's")
	require.False(t, changes(moved, base.T(window+1, 0)), "any other slot: the key stays")
	require.False(t, changes(newSeq2(t, s, 706), base.T(window, 0)), "already the signer's key: nothing moves")
}

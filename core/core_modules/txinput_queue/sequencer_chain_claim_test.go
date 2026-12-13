package txinput_queue

import (
	"crypto/ed25519"
	"crypto/rand"
	"testing"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/utxodb"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/stretchr/testify/require"
)

// TestSignersChainRequiresControl checks the input gate's notion of a known sequencer. A milestone
// signed by the controller of its chain predecessor counts as its chain, so it passes the
// unknown-sender gate and is paced by the chain. A transaction carrying the same chain ID but signed
// by another key does not: the chain ID it carries is only a claim, and taking it on its word would
// let any key pass the gate and fill the real sequencer's pace record until its own milestones are
// dropped as too close to another transaction of the same sender.
func TestSignersChainRequiresControl(t *testing.T) {
	privKey := ledger.InitWithTestingLedgerData()
	t.Cleanup(ledger.ResetForTesting)
	u := utxodb.NewUTXODB(privKey, true)
	chainID := *u.GenesisChainID()
	chainIn, err := u.SugaredStateReader().GetChainOutputWithChainID(chainID)
	require.NoError(t, err)
	output := func(oid base.OutputID, _ base.ChainID) *ledger.Output { return u.SugaredStateReader().GetOutput(oid) }

	// a milestone on the bootstrap chain at a non-branch tick of the next slot, signed by key
	milestone := func(key ed25519.PrivateKey) *transaction.Transaction {
		txBytes, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
			SeqName:       "claim",
			Timestamp:     base.T(chainIn.ID.Slot()+1, 10),
			ChainInput:    &chainIn,
			SignatureType: base.SignatureTypeED25519,
			PrivateKey:    key,
			PublicKey:     key.Public().(ed25519.PublicKey),
		})
		require.NoError(t, err)
		// parsed as the queue sees it at the pace check: after partial validation, which sets the sequencer data
		tx, err := transaction.ParseWithPartialValidation(txBytes)
		require.NoError(t, err)
		return tx
	}

	genesisKey, _ := u.GenesisKeys()
	genuine := milestone(genesisKey)
	holder, err := genuine.HolderID()
	require.NoError(t, err)
	got, ok := signersChain(genuine, holder, output)
	require.True(t, ok, "the controller's own milestone must count as its chain")
	require.Equal(t, chainID, got)

	_, otherKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	claim := milestone(otherKey)
	require.Equal(t, chainID, claim.SequencerTransactionData().SequencerID, "the claim names the same chain")
	holder, err = claim.HolderID()
	require.NoError(t, err)
	_, ok = signersChain(claim, holder, output)
	require.False(t, ok, "a key that does not control the chain predecessor must not pass as that sequencer")

	// a predecessor this node does not know yet: not counted as the chain, the gate falls back to the signer
	_, ok = signersChain(genuine, holder, func(base.OutputID, base.ChainID) *ledger.Output { return nil })
	require.False(t, ok)
}

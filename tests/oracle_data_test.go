package tests

import (
	"bytes"
	"crypto/ed25519"
	"encoding/json"
	"sync"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/multistate"
	"github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/lunfardo314/proxima/sequencer"
	"github.com/stretchr/testify/require"
)

// Sequencers declaring a static vote through the node config's oracle section (kb/oracle_data.md):
// every branch the attacher accepted commits to its oracle data on the stem, the commitment was
// checked by the attacher against the branch's own delta, and the stored oracle data of a committed
// branch hashes to it and names the declaring sequencers.
func TestOracleDataVotes(t *testing.T) {
	const (
		maxSlots    = 100
		nSequencers = 2 // in addition to bootstrap, which declares nothing
		runTime     = 20 * time.Second
	)
	testData := initMultiSequencerTest(t, nSequencers)
	testData.seqOptions = append(testData.seqOptions, sequencer.WithOracle(map[string]json.RawMessage{
		"vote1": json.RawMessage(`"y"`),
	}))
	testData.startSequencersWithTimeout(maxSlots)
	time.Sleep(runTime)
	require.True(t, testData.stopAndWait(5*time.Second))
	time.Sleep(time.Second) // the txstore writer flushes within its delay

	declarers := make(map[oracle.Prefix]bool)
	for _, o := range testData.chainOrigins {
		declarers[oracle.PrefixOf(o.ChainID)] = true
	}

	store := testData.wrk.StateStore()
	oracleStore := testData.wrk.TxBytesStore().(interface {
		GetOracleData(*base.TransactionID) []byte
	})
	var numBranches, numWithData int
	for _, bd := range multistate.FetchBranchDataMulti(store, multistate.FetchAllRootRecords(store)...) {
		branchID := bd.Stem.ID.TransactionID()
		if branchID.Slot() == 0 {
			continue // genesis, not built by a sequencer
		}
		dd, ok := bd.Stem.Output.DAGDeltaData()
		require.True(t, ok)
		numBranches++
		require.True(t, dd.HasOracleCommitment, "the reference builder always commits: %s", branchID.StringShort())
		if len(dd.OracleCommitment) == 0 {
			continue
		}
		data := oracleStore.GetOracleData(&branchID)
		require.NotNil(t, data, "oracle data of %s not stored", branchID.StringShort())
		require.True(t, bytes.Equal(oracle.Commitment(data), dd.OracleCommitment))
		od, err := oracle.Parse(data)
		require.NoError(t, err)
		require.Len(t, od.Keys, 1)
		require.Equal(t, "vote1", string(od.Keys[0].Key))
		for _, e := range od.Keys[0].Entries {
			require.Equal(t, []byte("y"), e.Value)
			require.True(t, declarers[od.Dictionary[e.Index]], "only the configured sequencers declare")
		}
		numWithData++
	}
	t.Logf("branches: %d, with oracle data: %d", numBranches, numWithData)
	require.Greater(t, numWithData, 0)
}

// The attacher's check of a branch's oracle commitment: the honest commitment (empty here, since the
// hand-built chain declares nothing) is accepted, a wrong one rejects the branch, and a stem without
// element 5, as an earlier release builds it, is accepted uncommitted.
func TestOracleCommitmentCheck(t *testing.T) {
	// the hand-built sequencer chains declare coverage deltas the monotonicity check does not admit
	defer reinitTestLedgerNoCoverageMonotonicity()()
	cases := []struct {
		name   string
		modify func(a *txbuilder_seq.StemAggregates)
		good   bool
	}{
		{"honest", func(*txbuilder_seq.StemAggregates) {}, true},
		{"wrong", func(a *txbuilder_seq.StemAggregates) { a.OracleCommitment = bytes.Repeat([]byte{0xAA}, 32) }, false},
		{"absent", func(a *txbuilder_seq.StemAggregates) { a.OracleUncommitted = true }, true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			testData := initLongConflictTestData(t, 10, 10, 2)
			testData.makeSeqBeginnings(false)
			testData.makeSeqChains(10)
			testData.txBytesAttach()
			for _, txSequence := range testData.seqChain {
				for _, tx := range txSequence {
					_, err := testData.wrk.TxBytesStore().PersistTxBytes(tx.Bytes())
					require.NoError(t, err)
				}
			}
			distribBD := testData.wrk.Branches().Get(testData.distributionBranchTxID)
			require.NotNil(t, distribBD)

			chainIn := testData.seqChain[0][len(testData.seqChain[0])-1].SequencerOutput().MustAsChainOutput()
			targetTs := chainIn.Timestamp().NextSlotBoundary()
			stemAggs := computeStemAggregates(t, testData.wrk, &chainIn.OutputWithID, testData.distributionBranchTxID, targetTs)
			require.Nil(t, stemAggs.OracleCommitment, "nothing is declared")
			c.modify(&stemAggs)
			txBytesBranch, err := txbuilder_seq.MakeSimpleSequencerTransaction(txbuilder_seq.MakeSimpleSequencerTransactionParams{
				SeqName:        "seq0",
				ChainInput:     chainIn,
				StemInput:      distribBD.Stem,
				Timestamp:      targetTs,
				SignatureType:  base.SignatureTypeED25519,
				PrivateKey:     testData.privKeyAux,
				PublicKey:      testData.privKeyAux.Public().(ed25519.PublicKey),
				StemAggregates: &stemAggs,
			})
			require.NoError(t, err)

			var wg sync.WaitGroup
			wg.Add(1)
			vidBranch, err := attacher.AttachTransactionFromBytes(txBytesBranch, testData.wrk, attacher.WithAttachmentCallback(func(_ *vertex.WrappedTx, _ error) {
				wg.Done()
			}))
			require.NoError(t, err)
			wg.Wait()
			testData.stopAndWait()

			if c.good {
				require.EqualValues(t, vertex.Good.String(), vidBranch.GetTxStatus().String(), "%v", vidBranch.GetError())
				return
			}
			require.EqualValues(t, vertex.Bad.String(), vidBranch.GetTxStatus().String())
			require.ErrorContains(t, vidBranch.GetError(), "OracleCommitment")
		})
	}
}

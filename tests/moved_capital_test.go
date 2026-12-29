package tests

import (
	"crypto/ed25519"
	"encoding/json"
	"math"
	"testing"
	"time"

	"github.com/lunfardo314/proxima/core/attacher"
	"github.com/lunfardo314/proxima/core/vertex"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/oracle"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/utxodb"
	seqoracle "github.com/lunfardo314/proxima/sequencer/oracle"
	"github.com/lunfardo314/proxima/sequencer/txbuilder_seq"
	"github.com/lunfardo314/proxima/util"
	"github.com/stretchr/testify/require"
)

// Tests of capital moved between sequencer chains within one slot: chain 4 ends and chain 3 takes its
// balance in. From vertex.SpentMilestoneSlot that capital counts once, with the chain holding it.

func withSpentMilestoneRule(on bool) func() {
	saved := vertex.SpentMilestoneSlot
	vertex.SpentMilestoneSlot = math.MaxUint32
	if on {
		vertex.SpentMilestoneSlot = 0
	}
	return func() { vertex.SpentMilestoneSlot = saved }
}

// endChain ends the chain of the milestone and returns the plain output holding its balance.
func (d *sharedScoreData) endChain(ms *transaction.Transaction) *ledger.OutputWithID {
	in := ms.SequencerOutput().MustAsChainOutput()
	end, err := utxodb.MakeEndChainTransaction(utxodb.EndChainParams{
		ChainIn:    in,
		Timestamp:  in.Timestamp().AddTicks(int(ledger.L(0).TransactionPace)),
		PrivateKey: d.privKeyAux,
	})
	require.NoError(d.t, err)
	d.storeTransactions(end)
	return end.MustProducedOutputWithIDAt(0)
}

// TestSharedScoreMovedCapital: chains 3 and 4 hold two fifths of the active capital, below the half
// that shares content. When chain 4's balance moves into chain 3, the milestone it was spent from must
// not weigh too: it would make them three fifths. The control is chain 3 endorsing chain 4 instead.
func TestSharedScoreMovedCapital(t *testing.T) {
	defer reinitTestLedgerNoCoverageMonotonicity()()
	defer withSharedScore(true)()
	score := func(move bool) uint64 {
		d := startShared(t)
		defer d.stopAndWait()
		var g3 *transaction.Transaction
		if move {
			g3 = d.milestoneWith(d.first[3].SequencerOutput().MustAsChainOutput(), []*ledger.OutputWithID{d.endChain(d.first[4])})
		} else {
			g3 = d.milestone(d.first[3], d.first[4])
		}
		d.storeTransactions(g3)
		_, ret := d.branchScore(d.milestone(d.first[0], g3))
		return ret
	}
	for _, on := range []bool{false, true} {
		restore := withSpentMilestoneRule(on)
		endorsed, moved := score(false), score(true)
		restore()
		t.Logf("rule on: %v, score endorsed: %s, moved: %s", on, util.Th(endorsed), util.Th(moved))
		if on {
			require.LessOrEqual(t, moved, endorsed, "the same capital gains nothing by moving")
		} else {
			require.Greater(t, moved, endorsed, "before the slot it counts twice")
		}
	}
}

// declaring makes a milestone declaring one oracle key, extending the chain output.
func (d *sharedScoreData) declaring(key string, extend *ledger.OutputWithChainID, extra []*ledger.OutputWithID, endorse ...base.TransactionID) *transaction.Transaction {
	ts := extend.Timestamp()
	for _, id := range endorse {
		ts = base.MaximumTime(ts, id.Timestamp())
	}
	for _, o := range extra {
		ts = base.MaximumTime(ts, o.Timestamp())
	}
	noVersion := false
	txb, err := txbuilder_seq.New(txbuilder_seq.Params{
		Timestamp:     notBeforePostBranch(ts.AddTicks(int(ledger.L(0).TransactionPaceSequencer))),
		Predecessor:   extend,
		SignatureType: base.SignatureTypeED25519,
		PrivateKey:    d.privKeyAux,
		PublicKey:     d.privKeyAux.Public().(ed25519.PublicKey),
		OracleConfig:  &seqoracle.NodeConfig{Values: map[string]json.RawMessage{key: json.RawMessage(`"y"`)}, DeclareVersion: &noVersion},
	})
	require.NoError(d.t, err)
	for _, id := range endorse {
		require.NoError(d.t, txb.AddEndorsement(id))
	}
	for _, o := range extra {
		require.NoError(d.t, txb.AddSimpleInput(*o))
	}
	txBytes, _, err := txb.BytesWithInputLoader()
	require.NoError(d.t, err)
	tx, err := transaction.ParseWithPartialValidation(txBytes)
	require.NoError(d.t, err)
	d.storeTransactions(tx)
	return tx
}

// TestOracleMovedCapital: the first milestones of chains 1, 3 and 4 declare a key each, and later
// milestones declare nothing, as the sequencer does. An ordinary declaration stands through the later
// milestones, before the slot and from it. From the slot the chain which ended is left out, and the
// chain which took its balance in ranks with the capital it holds at the end. Each branch is attached
// with the oracle commitment enforced, so its builder and the verifier agree.
func TestOracleMovedCapital(t *testing.T) {
	defer reinitTestLedgerNoCoverageMonotonicity()()
	defer withSharedScore(true)()
	savedSlot := attacher.OracleEnforcementSlot
	attacher.OracleEnforcementSlot = 0
	defer func() { attacher.OracleEnforcementSlot = savedSlot }()

	keys := func(move bool) []string {
		d := startShared(t)
		defer d.stopAndWait()
		first := make(map[int]*transaction.Transaction)
		for i, key := range map[int]string{1: "a1", 3: "k3", 4: "k4"} {
			first[i] = d.declaring(key, d.before[i].SequencerOutput().MustAsChainOutput(), nil, d.parent.ID())
		}
		var g3 *transaction.Transaction
		if move {
			g3 = d.milestoneWith(first[3].SequencerOutput().MustAsChainOutput(), []*ledger.OutputWithID{d.endChain(first[4])})
		} else {
			g3 = d.milestone(first[3], first[4])
		}
		d.storeTransactions(g3)
		tip := d.milestone(d.first[0], g3, first[1])
		d.storeTransactions(tip)
		br := d.makeBranch(tip.SequencerOutput().MustAsChainOutput(), d.parent)
		d.storeTransactions(br)
		attachGood(t, d.longConflictTestData, br)
		// the store is written with a short delay
		require.Eventually(t, func() bool { return d.wrk.GetOracleData(br.ID()) != nil }, 5*time.Second, 20*time.Millisecond)
		data, err := oracle.Parse(d.wrk.GetOracleData(br.ID()))
		require.NoError(t, err)
		var ret []string
		for _, kv := range data.Keys {
			ret = append(ret, string(kv.Key))
		}
		return ret
	}
	for _, on := range []bool{false, true} {
		restore := withSpentMilestoneRule(on)
		ordinary, moved := keys(false), keys(true)
		restore()
		t.Logf("rule on: %v, ordinary: %v, moved: %v", on, ordinary, moved)
		require.ElementsMatch(t, []string{"a1", "k3", "k4"}, ordinary, "a later milestone without a declaration keeps it")
		if on {
			require.Equal(t, []string{"k3", "a1"}, moved, "ranked by the capital at the end, the ended chain left out")
		} else {
			require.ElementsMatch(t, []string{"a1", "k3", "k4"}, moved)
		}
	}
}

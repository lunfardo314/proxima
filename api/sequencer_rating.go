package api

import (
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/transaction"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
)

// TxBytesReader is the part of the txstore the sequencer list needs.
type TxBytesReader interface {
	GetTxBytes(txid *base.TransactionID) []byte
}

// ProducedByBootstrapTx reports whether the transaction of the output carries an explicit
// baseline, read off the stored transaction bytes. An output whose transaction the node does
// not hold counts as not bootstrap.
func ProducedByBootstrapTx(store TxBytesReader, oid base.OutputID) bool {
	txid := oid.TransactionID()
	txBytes := store.GetTxBytes(&txid)
	if len(txBytes) == 0 {
		return false
	}
	tx, err := transaction.ParseLibraryAgnostic(txBytes)
	if err != nil {
		return false
	}
	_, isBootstrap := tx.ExplicitBaseline()
	return isBootstrap
}

// SequencerCandidate reads off a sequencer output and its parsed chain
// constraint what the sequencer rating needs (kb/sequencer_rating.md), so the
// wallet's 'proxi node seq_rating', the chain explorer and the monitor rate
// the same facts. An output without sequencer data leaves delegators
// everything and asks no fee.
func SequencerCandidate(id base.ChainID, o *ledger.OutputWithID, cc *ledger.ChainConstraint) txbuildercore.SequencerCandidate {
	c := txbuildercore.SequencerCandidate{
		ID:           id,
		Slot:         o.ID.Slot(),
		OriginSlot:   cc.OriginSlot,
		Transits:     cc.TransitionCounter,
		Balance:      o.Output.TokenBalance(),
		ShareLeft:    1000,
		MinimumTopUp: txbuildercore.MinimumTopUpAmount,
	}
	if frozen := o.Output.FrozenCoverage(0); frozen > 0 {
		c.FrozenCoverage = uint64(frozen)
	}
	if sd, err := ledger.ParseSequencerData(o.Output); err == nil {
		c.Name = sd.Name()
		c.ShareLeft -= sd.InflationProfitMarginPromille()
		c.MinimumFee = sd.MinimumFee()
		c.MinimumTopUp = max(sd.MinimumTopUp(), txbuildercore.MinimumTopUpAmount)
		if bound, limited := sd.MaxFrozenCoverage(); limited {
			c.MaxFrozen = &bound
		}
		c.MaxFrozenDelegations = sd.MaxFrozenDelegations
		c.Decommissioning = sd.IsDecommissioning()
		c.AltTarget = sd.AlternativeTarget()
	}
	return c
}

// SequencerRating is a sequencer's place in the delegation rating: the
// weighted rank sum (smaller is better), its 1-based position in the draw
// order and the probability, in percent, that a wallet drawing a random
// delegation target picks it.
type SequencerRating struct {
	Rating      int     `json:"rating"`
	Position    int     `json:"position"`
	Probability float64 `json:"probability"`
}

// DelegationRatings rates the sequencers as delegation targets the way a
// price-taking wallet drawing a random target does: only those active within
// txbuildercore.ActiveSequencerSlots of the LRB, not by a bootstrap
// transaction, leaving delegators anything and with room under their
// max_frozen bound take part. Keyed by chain ID; a sequencer not rated is absent.
func DelegationRatings(candidates []txbuildercore.SequencerCandidate, lrbSlot uint32) map[base.ChainID]SequencerRating {
	active := make([]txbuildercore.SequencerCandidate, 0, len(candidates))
	for _, c := range candidates {
		if c.Active(lrbSlot) {
			active = append(active, c)
		}
	}
	rated := txbuildercore.RateSequencers(txbuildercore.DelegationCandidates(active, 0, 0), txbuildercore.DelegationCriteria(0))
	total := txbuildercore.DrawWeightTotal(len(rated))
	ret := make(map[base.ChainID]SequencerRating, len(rated))
	for p, r := range rated {
		ret[r.ID] = SequencerRating{
			Rating:      r.Rating,
			Position:    p + 1,
			Probability: 100 * float64(r.Weight) / float64(total),
		}
	}
	return ret
}

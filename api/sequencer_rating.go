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

// SequencerRating is a sequencer's place in the delegation draw: its 1-based
// position in the draw order, the probability, in percent, that a wallet drawing
// a random delegation target picks it, its draw weight relative to a sequencer
// keeping no cut with a capital factor of 1, and its capital factor
// (txbuildercore.SequencerCandidate.CapitalFactor), 1 to 1.5.
type SequencerRating struct {
	Position      int     `json:"position"`
	Probability   float64 `json:"probability"`
	Weight        float64 `json:"weight"`
	CapitalFactor float64 `json:"capital_factor"`
}

// RatingDelegationPROX is the delegation size the node rates for, in PROX: the
// size a consolidator grows its delegations to by default
// (consolidator.DefaultTargetSizePROX). It decides which sequencers the C2
// filter leaves out.
const RatingDelegationPROX = 10_000

// DelegationRatings rates the sequencers as delegation targets the way a
// price-taking wallet drawing a random target for a delegation of
// RatingDelegationPROX does, with the same filters: active within
// txbuildercore.ActiveSequencerSlots of the LRB and not by a bootstrap
// transaction, not decommissioning, keeping a cut and leaving delegators
// something, able to freeze under consts' minimum sequencer balance or coverage,
// with room under their max_frozen bound, and not lifted above C2 of the
// supply. Keyed by chain ID; a sequencer not rated is absent. The wallet's
// tag-along fee ceiling is its own and is not applied.
func DelegationRatings(candidates []txbuildercore.SequencerCandidate, lrbSlot uint32, supply uint64, consts *txbuildercore.Constants) map[base.ChainID]SequencerRating {
	amount := RatingDelegationPROX * consts.SmallestAmountsPerBaseToken
	active := make([]txbuildercore.SequencerCandidate, 0, len(candidates))
	for _, c := range candidates {
		if c.Active(lrbSlot) {
			c.C1 = txbuildercore.LotteryC1(supply)
			c.MinBalance, c.MinCoverage = consts.MinSequencerBalance, consts.MinSequencerCoverage
			active = append(active, c)
		}
	}
	eligible := txbuildercore.WithinLotteryRange(txbuildercore.DelegationCandidates(active, 0, amount), amount)
	weighted := txbuildercore.WeighDelegationTargets(eligible)
	total := float64(txbuildercore.TotalWeight(weighted))
	const unit = float64(uint64(1)<<32) * txbuildercore.CapitalFactorOne
	ret := make(map[base.ChainID]SequencerRating, len(weighted))
	for p, w := range weighted {
		ret[w.ID] = SequencerRating{
			Position:      p + 1,
			Probability:   100 * float64(w.Weight) / total,
			Weight:        float64(w.Weight) / unit,
			CapitalFactor: float64(w.CapitalFactor()) / txbuildercore.CapitalFactorOne,
		}
	}
	return ret
}

package consolidator

import (
	"io"
	"testing"

	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/stretchr/testify/require"
)

// The decommissioning hints (kb/seq_decommission.md): a delegation moved off a target that is
// decommissioning or down goes to that target's alt_target when the alternative passes what a
// random target must, one hop only; otherwise to the draw.

const hintsLRBSlot = 10_000
const hintsEpoch = 600

// hintSeq is a sequencer active at hintsLRBSlot, leaving 900 promille.
func hintSeq(idByte byte) txbuildercore.SequencerCandidate {
	c := target(idByte, 900, 30_000*prox)
	c.Slot = hintsLRBSlot
	return c
}

func listing(cs ...txbuildercore.SequencerCandidate) map[base.ChainID]txbuildercore.SequencerCandidate {
	ret := make(map[base.ChainID]txbuildercore.SequencerCandidate, len(cs))
	for _, c := range cs {
		ret[c.ID] = c
	}
	return ret
}

func TestAlternativeTarget(t *testing.T) {
	alt := hintSeq(2)
	withAlt := func(c txbuildercore.SequencerCandidate, a base.ChainID) txbuildercore.SequencerCandidate {
		c.AltTarget = &a
		return c
	}
	leaving := withAlt(hintSeq(1), alt.ID)
	leaving.Decommissioning = true
	pick := func(cur txbuildercore.SequencerCandidate, all map[base.ChainID]txbuildercore.SequencerCandidate) (*txbuildercore.SequencerCandidate, string) {
		return AlternativeTarget(cur, all, hintsLRBSlot, hintsEpoch, 100*prox, testMaxFee)
	}

	// decommissioning, the alternative eligible: taken
	a, why := pick(leaving, listing(leaving, alt))
	require.NotNil(t, a)
	require.Equal(t, alt.ID, a.ID)
	require.Empty(t, why)

	// the hint does not apply to an active sequencer that is not decommissioning, nor to one
	// inactive for less than an epoch: no alternative and nothing to warn about
	serving := withAlt(hintSeq(1), alt.ID)
	a, why = pick(serving, listing(serving, alt))
	require.Nil(t, a)
	require.Empty(t, why)
	briefly := serving
	briefly.Slot = hintsLRBSlot - 100
	a, why = pick(briefly, listing(briefly, alt))
	require.Nil(t, a)
	require.Empty(t, why)

	// down for more than an epoch: taken
	down := serving
	down.Slot = hintsLRBSlot - hintsEpoch - 1
	a, _ = pick(down, listing(down, alt))
	require.NotNil(t, a)

	// an alternative that is not eligible falls through to the draw, with a reason
	altLeaving := withAlt(alt, hintSeq(3).ID) // decommissioning itself: its own alt_target is not read
	altLeaving.Decommissioning = true
	altInactive := alt
	altInactive.Slot = hintsLRBSlot - 10
	altFull := alt
	altFull.MaxFrozen = new(uint64)
	altDear := alt
	altDear.MinimumFee = 2 * testMaxFee
	for name, all := range map[string]map[base.ChainID]txbuildercore.SequencerCandidate{
		"decommissioning": listing(leaving, altLeaving, hintSeq(3)),
		"inactive":        listing(leaving, altInactive),
		"no room":         listing(leaving, altFull),
		"fee":             listing(leaving, altDear),
		"unknown":         listing(leaving),
	} {
		a, why = pick(leaving, all)
		require.Nil(t, a, name)
		require.NotEmpty(t, why, name)
	}
	self := withAlt(hintSeq(1), hintSeq(1).ID)
	self.Decommissioning = true
	a, why = pick(self, listing(self))
	require.Nil(t, a)
	require.NotEmpty(t, why)
}

// A consumable delegation on a decommissioning target is stale, unless the target is the one
// the wallet is configured to delegate to.
func TestClassifyDecommissioning(t *testing.T) {
	c := &txbuildercore.Constants{DelegationEpochSlots: 600, SafeRevocationSlots: 60}
	seq := hintSeq(1)
	seq.Decommissioning = true
	market := listing(seq)
	d := &ownDelegation{
		view: &txbuildercore.DelegationOutputView{OriginSlot: hintsLRBSlot, Target: seq.ID},
		oid:  base.MustNewOutputID(base.RandomTransactionID(false, 2, base.T(hintsLRBSlot, 50)), 0),
	}
	k := &Consolidator{consts: c}
	k.classify([]*ownDelegation{d}, market, hintsLRBSlot+1)
	require.Contains(t, d.stale, "decommissioning")

	k.cfg.DelegateTo = &seq.ID
	k.classify([]*ownDelegation{d}, market, hintsLRBSlot+1)
	require.Empty(t, d.stale, "a configured target is kept")
}

// The order of chooseDelegationTarget: the configured sequencer; else the eligible alt_target of
// the target the delegation leaves; else the draw, which never picks a decommissioning one.
func TestChooseDelegationTargetFollowsAltTarget(t *testing.T) {
	ledger.ResetForTesting()
	ledger.InitWithTestingLedgerData()
	leaving := hintSeq(1)
	leaving.Decommissioning = true
	alt := hintSeq(2)
	leaving.AltTarget = &alt.ID
	others := []txbuildercore.SequencerCandidate{hintSeq(3), hintSeq(4), hintSeq(5)}
	all := listing(append([]txbuildercore.SequencerCandidate{leaving, alt}, others...)...)

	k := &Consolidator{cfg: Config{TagAlongMaxFee: testMaxFee}, consts: ledger.L(base.MaxSlot).Constants,
		sequencers: all, lrbSlot: hintsLRBSlot, log: io.Discard}
	for i := 0; i < 50; i++ {
		c, err := k.chooseDelegationTarget(all, 100*prox, &leaving.ID)
		require.NoError(t, err)
		require.Equal(t, alt.ID, c.ID)

		c, err = k.chooseDelegationTarget(all, 100*prox, nil)
		require.NoError(t, err)
		require.NotEqual(t, leaving.ID, c.ID, "a decommissioning sequencer is never drawn")
	}

	// the alternative not eligible: the draw
	altLeaving := alt
	altLeaving.Decommissioning = true
	k.sequencers = listing(append([]txbuildercore.SequencerCandidate{leaving, altLeaving}, others...)...)
	for i := 0; i < 50; i++ {
		c, err := k.chooseDelegationTarget(k.sequencers, 100*prox, &leaving.ID)
		require.NoError(t, err)
		require.NotEqual(t, leaving.ID, c.ID)
		require.NotEqual(t, alt.ID, c.ID)
	}

	// a configured target comes first
	k.sequencers = all
	k.cfg.DelegateTo = &others[0].ID
	c, err := k.chooseDelegationTarget(all, 100*prox, &leaving.ID)
	require.NoError(t, err)
	require.Equal(t, others[0].ID, c.ID)
}

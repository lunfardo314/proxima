package node_cmd

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/proxi/glb"
	"github.com/lunfardo314/proxima/util"
	"github.com/spf13/cobra"
)

func initSeqRatingCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "seq_rating",
		Short: "rates the active sequencers as delegation targets, most likely first; --tag_along rates them as tag-along targets",
		Long: `Prints the sequencers active in the node's LRB state in the order a 'random'
target is drawn from, with the draw probability.

Delegation: each candidate is drawn in proportion to its weight,
2^(-cut/20) x capital factor. The cut is in promille: every 20 promille halve
the odds. The capital factor is the slope of the lottery curve at the
sequencer's own balance plus frozen coverage, floored at 1: 1 below C1/2,
rising to 1.5 at C1, 1 from C1 to C2 (C1 = supply/110, C2 = 2 C1). Candidates
are active, not decommissioning, keep a cut and leave delegators something,
can freeze, have room for --amount under their max_frozen bound and are not
lifted above C2 by it (all are kept when none stays within C2), as for the
price-taking 'proxi node consolidate'. 'proxi node delegate' additionally drops
those leaving less than its --cut.

Tag-along: rank under each criterion, the rating (the weighted sum of the
ranks, smaller is better), drawn linearly by position. Criteria: the minimum
fee (ascending, x5), the balance, the transit count and the transit rate
(capped at the median). See kb/sequencer_rating.md.`,
		Args: cobra.NoArgs,
		Run:  runSeqRatingCmd,
	}
	cmd.Flags().Bool("tag_along", false, "rate as tag-along targets instead of delegation targets")
	cmd.Flags().Uint64("amount", api.RatingDelegationPROX, "delegation size in PROX the delegation draw is for")
	cmd.InitDefaultHelpCmd()
	return cmd
}

func runSeqRatingCmd(cmd *cobra.Command, _ []string) {
	tagAlong, _ := cmd.Flags().GetBool("tag_along")
	amountProx, _ := cmd.Flags().GetUint64("amount")

	active, inactive, err := glb.FetchSequencerCandidates()
	glb.AssertNoError(err)

	if tagAlong {
		printTagAlongRating(active)
	} else {
		printDelegationRating(active, amountProx*glb.GetLedgerConstants().SmallestAmountsPerBaseToken)
	}
	if len(inactive) > 0 {
		glb.Infof("")
		glb.Infof("not active (no settled milestone in the last %d slots, or a bootstrap one):", txbuildercore.ActiveSequencerSlots)
		for _, c := range inactive {
			kind := ""
			if c.Bootstrap {
				kind = " (bootstrap)"
			}
			if c.Decommissioning {
				kind += " (decommissioning)"
			}
			glb.Infof("     %s  %-12s  last milestone in slot %d%s", c.ID.String(), c.Name, c.Slot, kind)
		}
	}
}

func printDelegationRating(active []txbuildercore.SequencerCandidate, amount uint64) {
	eligible := txbuildercore.WithinLotteryRange(txbuildercore.DelegationCandidates(active, 0, amount), amount)
	weighted := txbuildercore.WeighDelegationTargets(eligible)
	total := float64(txbuildercore.TotalWeight(weighted))
	var c1 uint64
	if len(active) > 0 {
		c1 = active[0].C1
	}
	glb.Infof("delegation draw of %s among the %d of %d sequencers active in the last %d slots that qualify",
		util.Prox(amount), len(weighted), len(active), txbuildercore.ActiveSequencerSlots)
	glb.Infof("weight = 2^(-cut/%d) x capital factor; C1 = %s, C2 = %s PROX; cut in promille, capital in PROX",
		txbuildercore.DelegationCutHalfLife, prox2(c1), prox2(2*c1))
	glb.Infof("")

	const unit = float64(uint64(1)<<32) * txbuildercore.CapitalFactorOne
	glb.Infof("%3s  %-50s  %-12s  %6s  %4s  %20s  %6s  %6s  %7s  %12s",
		"#", "sequencer", "name", "draw", "cut", "capital", "factor", "weight", "uptime", "transits")
	for p, w := range weighted {
		glb.Infof("%3d  %s  %-12s  %5.1f%%  %4d  %20s  %6.3f  %6.3f  %7s  %12s",
			p+1, w.ID.String(), w.Name, 100*float64(w.Weight)/total, w.Cut(), prox2(w.Balance+w.FrozenCoverage),
			float64(w.CapitalFactor())/txbuildercore.CapitalFactorOne, float64(w.Weight)/unit,
			fmt.Sprintf("%d/%d", w.Uptime, txbuildercore.UptimeWindowSlots), util.Th(w.Transits, ","))
	}

	drawn := make(map[base.ChainID]bool, len(weighted))
	for _, w := range weighted {
		drawn[w.ID] = true
	}
	var left []string
	for _, c := range active {
		if drawn[c.ID] {
			continue
		}
		var why string
		switch {
		case c.Decommissioning:
			why = "decommissioning, alt_target " + altTargetString(c.AltTarget)
		case c.ShareLeft == 0 || c.ShareLeft >= 1000:
			why = "leaves delegators nothing, or keeps no cut"
		case !c.CanFreeze():
			why = "under the minimum sequencer balance and coverage"
		case !c.HasRoomFor(amount):
			why = "no room under its max_frozen bound"
		default:
			why = "lifted above C2"
		}
		left = append(left, fmt.Sprintf("     %s  %-12s  %s", c.ID.String(), c.Name, why))
	}
	if len(left) > 0 {
		glb.Infof("")
		glb.Infof("active but not drawn:")
		for _, l := range left {
			glb.Infof("%s", l)
		}
	}
}

func printTagAlongRating(active []txbuildercore.SequencerCandidate) {
	criteria := txbuildercore.TagAlongCriteria
	glb.Infof("tag-along rating of the %d sequencers active in the last %d slots", len(active), txbuildercore.ActiveSequencerSlots)
	names := make([]string, len(criteria))
	for i, c := range criteria {
		names[i] = fmt.Sprintf("%s (x%d)", c.Name, c.Weight)
	}
	glb.Infof("ranks are by: %s", strings.Join(names, " / "))
	glb.Infof("balance and frozen coverage in PROX, minimum fee in motes")
	glb.Infof("")

	rated := txbuildercore.RateSequencers(active, criteria)
	total := txbuildercore.DrawWeightTotal(len(rated))
	glb.Infof("%3s  %-50s  %-12s  %6s  %-14s  %6s  %5s  %12s  %20s  %20s  %7s  %10s  %6s",
		"#", "sequencer", "name", "rating", "ranks", "draw", "share", "min fee", "balance", "frozen", "uptime", "transits", "rate")
	for p, r := range rated {
		ranks := make([]string, len(r.Ranks))
		for i, rk := range r.Ranks {
			ranks[i] = strconv.Itoa(rk)
		}
		glb.Infof("%3d  %s  %-12s  %6d  %-14s  %5.1f%%  %5d  %12s  %20s  %20s  %7s  %10s  %6.2f",
			p+1, r.ID.String(), r.Name, r.Rating, strings.Join(ranks, "/"), 100*float64(r.Weight)/float64(total),
			r.ShareLeft, util.Th(r.MinimumFee, ","), prox2(r.Balance), prox2(r.FrozenCoverage), fmt.Sprintf("%d/%d", r.Uptime, txbuildercore.UptimeWindowSlots),
			util.Th(r.Transits, ","), float64(r.Transits)/float64(r.LifeSlots()))
	}
}

// altTargetString renders an alt_target hint, "none" when there is none.
func altTargetString(id *base.ChainID) string {
	if id == nil {
		return "none"
	}
	return id.String()
}

// prox2 renders motes as PROX with two decimals, truncated.
func prox2(motes uint64) string {
	return fmt.Sprintf("%s.%02d", util.Th(motes/base.PROX, ","), motes%base.PROX*100/base.PROX)
}

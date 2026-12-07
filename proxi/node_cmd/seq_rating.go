package node_cmd

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/proxi/glb"
	"github.com/lunfardo314/proxima/util"
	"github.com/spf13/cobra"
)

func initSeqRatingCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "seq_rating",
		Short: "rates the active sequencers as delegation targets, best on top; --tag_along rates them as tag-along targets",
		Long: `Prints the sequencers active in the node's LRB state in the order a 'random'
target is drawn from, best on top, with the rank under each criterion, the
rating (the weighted sum of the ranks, the price criterion weighing as much as
the others together, smaller is better) and the draw probability.

Delegation criteria: the share left to delegators (descending), the balance
(descending), the frozen-to-balance ratio (ascending), the chain's transit
count (descending) and its transit rate, transits per slot of the chain's life
(descending, every sequencer at or above the median ranking first); every sequencer
leaving anything is a candidate, as for the price-taking 'proxi node
consolidate'. 'proxi node delegate' additionally drops those leaving less than
its --cut. Tag-along criteria: the minimum fee (ascending), the balance, the
transit count and the transit rate. See kb/sequencer_rating.md.`,
		Args: cobra.NoArgs,
		Run:  runSeqRatingCmd,
	}
	cmd.Flags().Bool("tag_along", false, "rate as tag-along targets instead of delegation targets")
	cmd.InitDefaultHelpCmd()
	return cmd
}

func runSeqRatingCmd(cmd *cobra.Command, _ []string) {
	tagAlong, _ := cmd.Flags().GetBool("tag_along")

	active, inactive, err := glb.FetchSequencerCandidates()
	glb.AssertNoError(err)

	criteria := txbuildercore.DelegationCriteria(0)
	candidates := active
	var excluded, decommissioning []txbuildercore.SequencerCandidate
	if tagAlong {
		criteria = txbuildercore.TagAlongCriteria
		glb.Infof("tag-along rating of the %d sequencers active in the last %d slots", len(active), txbuildercore.ActiveSequencerSlots)
	} else {
		candidates = txbuildercore.DelegationCandidates(active, 0, 0)
		for _, c := range active {
			switch {
			case c.Decommissioning:
				decommissioning = append(decommissioning, c)
			case c.ShareLeft == 0 || c.ShareLeft == 1000:
				excluded = append(excluded, c)
			}
		}
		glb.Infof("delegation rating of the %d sequencers active in the last %d slots, leaving delegators anything and keeping a cut",
			len(candidates), txbuildercore.ActiveSequencerSlots)
	}
	names := make([]string, len(criteria))
	for i, c := range criteria {
		names[i] = fmt.Sprintf("%s (x%d)", c.Name, c.Weight)
	}
	glb.Infof("ranks are by: %s", strings.Join(names, " / "))
	glb.Infof("balance and frozen coverage in PROX, minimum fee in motes")
	glb.Infof("")

	rated := txbuildercore.RateSequencers(candidates, criteria)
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
	if len(excluded) > 0 {
		glb.Infof("")
		glb.Infof("active but leaving delegators nothing, or keeping no cut:")
		for _, c := range excluded {
			glb.Infof("     %s  %-12s", c.ID.String(), c.Name)
		}
	}
	if len(decommissioning) > 0 {
		glb.Infof("")
		glb.Infof("active but decommissioning, no delegation target:")
		for _, c := range decommissioning {
			glb.Infof("     %s  %-12s  alt_target %s", c.ID.String(), c.Name, altTargetString(c.AltTarget))
		}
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

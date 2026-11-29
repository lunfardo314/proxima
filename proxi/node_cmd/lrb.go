package node_cmd

import (
	"github.com/lunfardo314/proxima/global"
	"github.com/lunfardo314/proxima/proxi/glb"
	"github.com/spf13/cobra"
)

func initReliableBranchCmd() *cobra.Command {
	reliableBranchCmd := &cobra.Command{
		Use:     "lrb",
		Aliases: []string{"reliable_branch"},
		Short:   `retrieves latest reliable branch (lrb) info from the node`,
		Args:    cobra.NoArgs,
		Run:     runReliableBranchCmd,
	}

	reliableBranchCmd.InitDefaultHelpCmd()
	return reliableBranchCmd
}

func runReliableBranchCmd(_ *cobra.Command, _ []string) {
	earliestBranchIDs, err := glb.GetClient().GetEarliestBranchIDs()
	glb.AssertNoError(err)
	glb.Infof("earliest retained branches (floor, heaviest first):")
	for _, id := range earliestBranchIDs {
		glb.Infof("   %s (hex = %s)", id.String(), id.StringHex())
	}

	rootRecord, branchID, err := glb.GetClient().GetLatestReliableBranch()
	glb.AssertNoError(err)

	nodeInfo, err := glb.GetClient().GetNodeInfo()
	glb.AssertNoError(err)
	frac := healthyFractionAt(nodeInfo, branchID.Slot())

	nowis := glb.GetLedgerTimeNow()
	glb.Infof("---\nlatest reliable branch (LRB) is %d slots back from now:", nowis.Slot-branchID.Slot())
	glb.Infof("   branch id: %s, hex: %s", branchID.String(), branchID.StringHex())
	if glb.IsVerbose() {
		glb.Infof("   root record (verbose):\n%s", rootRecord.LinesVerbose(uint64(frac.Numerator), uint64(frac.Denominator), "     ").String())
	} else {
		glb.Infof("   root record:\n%s", rootRecord.Lines(uint64(frac.Numerator), uint64(frac.Denominator), "     ").String())
	}
}

// healthyFractionAt is the healthy-branch fraction the node applies to a branch in the slot: its
// health-relief fraction inside the window it publishes, the ledger's own fraction elsewhere.
func healthyFractionAt(nodeInfo *global.NodeInfo, slot uint32) global.Fraction {
	consts := glb.GetLedgerConstants()
	return nodeInfo.FractionHealthyBranchAt(slot, global.Fraction{
		Numerator:   int(consts.HealthyCoverageNumerator),
		Denominator: int(consts.HealthyCoverageDenominator),
	})
}

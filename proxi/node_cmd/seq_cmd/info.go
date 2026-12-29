package seq_cmd

import (
	"fmt"
	"sort"

	"github.com/lunfardo314/proxima/api"
	"github.com/lunfardo314/proxima/api/client"
	"github.com/lunfardo314/proxima/ledger"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/ledger/txbuildercore"
	"github.com/lunfardo314/proxima/proxi/glb"
	"github.com/lunfardo314/proxima/sequencer/oracle"
	"github.com/lunfardo314/proxima/sequencer/seqdata"
	"github.com/lunfardo314/proxima/util"
	"github.com/spf13/cobra"
	"golang.org/x/exp/maps"
)

func initSeqInfoCmd() *cobra.Command {
	seqSendCmd := &cobra.Command{
		Use:   "info",
		Short: `displays sequencer info: full sequencer data plus the delegations targeting it`,
		Args:  cobra.NoArgs,
		Run:   runSeqInfoCmd,
	}

	glb.AddFlagTarget(seqSendCmd)

	seqSendCmd.InitDefaultHelpCmd()
	return seqSendCmd
}

// delegationItem pairs a parsed delegation view with the underlying
// raw balance, for the targets-of-this-sequencer summary.
type delegationItem struct {
	view    *txbuildercore.DelegationOutputView
	balance uint64
}

func runSeqInfoCmd(_ *cobra.Command, _ []string) {
	seqID := sequencerInQuestion()

	lib := glb.GetTxLibrary()
	consts := glb.GetLedgerConstants()
	clnt := glb.GetClient()
	chains, _, err := clnt.GetAllChains()
	glb.AssertNoError(err)

	var seqUTXO *ledger.OutputWithChainID
	delegations := make([]delegationItem, 0)

	for _, ch := range chains {
		if ch.ChainID == seqID {
			seqUTXO = ch
			continue
		}
		view, ok, err := lib.ParseDelegationOutput(ch.Output.Output, ch.ID)
		if err != nil || !ok {
			continue
		}
		if view.Target == seqID {
			delegations = append(delegations, delegationItem{view: view, balance: ch.Output.TokenBalance()})
		}
	}
	glb.Assertf(seqUTXO != nil, "can't find chain output with ID %s", seqID.String())

	// Sequencer chain output summary. Singleton-free: lock symbol via
	// the wallet library, sequencer data via the singleton-free
	// ledger.ParseSequencerData (verified pure byte parse).
	printSequencerOutputSummary(lib, seqUTXO)
	printSequencerData(seqUTXO)
	printBranchStanding(consts, seqUTXO)

	currentSlot := glb.GetLedgerTimeNow().Slot
	defer printDecommissioningStatus(seqUTXO, delegations, currentSlot)

	if len(delegations) == 0 {
		glb.Infof("\nno delegations to display")
		return
	}
	sort.Slice(delegations, func(i, j int) bool {
		return delegations[i].balance > delegations[j].balance
	})
	glb.Infof("\ncurrent slot %d", currentSlot)
	glb.Infof("\n---- delegations (%d) ----", len(delegations))

	unfreezeBySlot := make(map[uint32]int)
	revocable := 0
	for _, d := range delegations {
		glb.Infof("   %s  %20s  %s  maxFreeze: %d  master: %s",
			d.view.ChainID.String(), util.Prox(d.balance),
			glb.DelegationStatusString(d.view, currentSlot, consts),
			consts.DelegationMaxFrozenEpochs,
			ledger.SigLock(d.view.MasterID).String())
		if d.view.IsInFrozenSlot(currentSlot, consts) {
			unfreezeBySlot[d.view.UnfreezeSlot(consts)]++
		}
		if d.view.IsInSafeRevocationWindow(currentSlot, consts) {
			revocable++
		}
	}

	slots := maps.Keys(unfreezeBySlot)
	sort.Slice(slots, func(i, j int) bool {
		return slots[i] < slots[j]
	})
	glb.Infof("\n---- unfreezes by slot ----")
	// epochSlots is identical across every delegation targeting this
	// sequencer (inlined and immutable). Pull it from the first
	// delegation; fall back to the wallet's Constants default if
	// there are none.
	epochSlots := consts.DelegationEpochSlots
	for _, s := range slots {
		epoch := consts.EpochFromSlotDirect(seqID, s, epochSlots)
		glb.Infof("   %d: %d (epoch %d)", s, unfreezeBySlot[s], epoch)
	}
	glb.Infof("number of unlockable by master: %d", revocable)
}

// printSequencerOutputSummary writes a wallet-side summary of the
// sequencer's chain output: chain metadata + balance + the controller
// lock symbol. Replaces the singleton-bound seqUTXO.LinesHR dump.
func printSequencerOutputSummary(lib *txbuildercore.Library[any], seqUTXO *ledger.OutputWithChainID) {
	glb.Infof("\n---- the chain output ----")
	glb.Infof("    chain ID:        %s", seqUTXO.ChainID.String())
	glb.Infof("    output ID:       %s", seqUTXO.ID.String())
	glb.Infof("    balance:         %s", util.Prox(seqUTXO.Output.TokenBalance()))
	// Lock symbol via the wallet library — singleton-free. A sigLock carries
	// no arguments: its holder ID is the index-value tuple at element 1, so
	// it is read from there and rendered like every other holder in proxi.
	if lockBin, err := seqUTXO.Output.ConstraintAt(ledger.ConstraintIndexLock); err == nil {
		if sym, _, _, err := lib.ParseBytecodeOneLevel(lockBin); err == nil {
			lockStr := sym
			if iv := seqUTXO.Output.IndexValues(); lib.SameFunction(sym, ledger.SigLockName) && len(iv) == 1 {
				var holder ledger.SigLock
				if copy(holder[:], iv[0]) == len(holder) {
					lockStr = holder.String()
				}
			}
			glb.Infof("    controller lock: %s", lockStr)
		}
	}
	if cc, err := lib.ParseChainConstraint(seqUTXO.Output.MustConstraintAt(ledger.ConstraintIndexChain)); err == nil {
		glb.Infof("    origin slot:     %d", cc.OriginSlot)
		glb.Infof("    transitions:     %d", cc.TransitionCounter)
		glb.Infof("    branches:        %d", cc.BranchCounter)
		totalInflation := cc.CumulativeChainInflation + cc.CumulativeBranchBonus
		glb.Infof("    cum. inflation:  %s (chain: %s, branch bonus: %s)",
			util.Prox(totalInflation), util.Prox(cc.CumulativeChainInflation), util.Prox(cc.CumulativeBranchBonus))
	}
}

// printSequencerData lists every key of the sequencer data carried by the
// chain output, the two an operator acts on first — the sequencer cut and the
// minimum fee — at the top. Keys are listed even when unset, so the reader sees
// the whole set rather than only what happens to be non-default; keys this
// build does not recognise are listed verbatim after the known ones.
func printSequencerData(seqUTXO *ledger.OutputWithChainID) {
	glb.Infof("\n---- sequencer data ----")
	if !seqUTXO.ID.IsSequencerTransaction() {
		glb.Infof("    (not a sequencer chain)")
		return
	}
	sd, err := ledger.ParseSequencerData(seqUTXO.Output)
	if err != nil {
		glb.Infof("    (cannot parse sequencer data: %v)", err)
		return
	}
	cut := sd.InflationProfitMarginPromille()
	glb.Infof("    profit_cut     sequencer (inflation) cut: %d promille (%.1f%%)", cut, float64(cut)/10)
	glb.Infof("    fee            minimum tag-along fee:     %s", util.Prox(sd.MinimumFee()))
	glb.Infof("    name           sequencer name:            '%s'", sd.Name())
	glb.Infof("    greedy         greedy:                    %v", sd.IsGreedy())
	glb.Infof("    pace           pace, ticks:               %d", sd.Pace())
	glb.Infof("    freeze_bounds  enforce freeze bounds:     %v", sd.IsFreezeBoundsEnforced())
	glb.Infof("    min_topup      minimum top-up request:    %s (floor %s)", util.Prox(max(sd.MinimumTopUp(), txbuildercore.MinimumTopUpAmount)), util.Prox(txbuildercore.MinimumTopUpAmount))
	glb.Infof("    bonus          branch bonus asked:        %s (library upgrades 7 and 8 only; at most %s)", util.Prox(sd.BranchBonus()), util.Prox(seqdata.DefaultBranchBonus))
	frozen := seqUTXO.Output.FrozenCoverage(0)
	if bound, limited := sd.MaxFrozenCoverage(); limited {
		glb.Infof("    max_frozen     frozen coverage bound:     %s (frozen now %s)", util.Prox(bound), util.ProxSigned(frozen))
	} else {
		glb.Infof("    max_frozen     frozen coverage bound:     unlimited (frozen now %s)", util.ProxSigned(frozen))
	}
	glb.Infof("    max_frozen_delegations  freezes per epoch:  %d", sd.MaxFrozenDelegationsPerEpoch())
	glb.Infof("    decommissioning  plans to stop:           %v (a hint for delegating wallets)", sd.IsDecommissioning())
	if alt := sd.AlternativeTarget(); alt != nil {
		glb.Infof("    alt_target     suggested to delegators:   %s", alt.String())
	} else {
		glb.Infof("    alt_target     suggested to delegators:   none")
	}
	if len(sd.Oracle) == 0 {
		glb.Infof("    oracle         declared values:           none")
	} else {
		glb.Infof("    oracle         declared values (kb/oracle_data.md):")
		oracleKeys := maps.Keys(sd.Oracle)
		sort.Strings(oracleKeys)
		for _, k := range oracleKeys {
			v, until, ok := seqdata.OracleEntryValue(sd.Oracle[k])
			switch {
			case oracle.IsBuiltin(k):
				glb.Infof("        %-8s (ignored, the sequencer provides this value itself)", k)
			case !ok:
				glb.Infof("        %-8s (not understood by this build, not declared): %s", k, string(sd.Oracle[k]))
			case until != nil:
				glb.Infof("        %-8s %q until slot %d", k, v, *until)
			default:
				glb.Infof("        %-8s %q until removed", k, v)
			}
		}
	}

	declareVersion := "not set, left to the node config (on by default)"
	if sd.DeclareVersion != nil {
		declareVersion = fmt.Sprintf("%v", *sd.DeclareVersion)
	}
	glb.Infof("    declare_version  node version declared:   %s", declareVersion)

	unknown := sd.UnknownKeys()
	if len(unknown) == 0 {
		return
	}
	keys := maps.Keys(unknown)
	sort.Strings(keys)
	glb.Infof("    keys not recognised by this build:")
	for _, k := range keys {
		glb.Infof("    %-14s %s", k, string(unknown[k]))
	}
}

// printDecommissioningStatus answers "can this sequencer be stopped now":
// nothing frozen and no tag-along request waiting for it. Stopping while
// delegations are frozen loses the advance their remaining spans have not yet
// earned back, and takes their coverage out of the network until they run out
// (kb/seq_decommission.md).
func printDecommissioningStatus(seqUTXO *ledger.OutputWithChainID, delegations []delegationItem, currentSlot uint32) {
	consts := glb.GetLedgerConstants()
	clnt := glb.GetClient()

	glb.Infof("\n---- decommissioning ----")
	var frozenCount int
	var frozenAmount uint64
	var lastUnfreeze uint32
	var sources []string
	var shares []uint16
	for _, d := range delegations {
		if !d.view.IsInFrozenSlot(currentSlot, consts) {
			continue
		}
		frozenCount++
		frozenAmount += d.balance
		unfreeze := d.view.UnfreezeSlot(consts)
		lastUnfreeze = max(lastUnfreeze, unfreeze)
		sources = append(sources, glb.ChainInflationMultiStepSource(d.balance, currentSlot, unfreeze-currentSlot))
		shares = append(shares, d.view.AdvanceShare)
	}
	if frozenCount == 0 {
		glb.Infof("    frozen delegations:  none")
	} else {
		glb.Infof("    frozen delegations:  %d, holding %s", frozenCount, util.Prox(frozenAmount))
		glb.Infof("    last freeze ends:    slot %d, %s", lastUnfreeze,
			consts.ClockTime(base.T(lastUnfreeze, 0)).UTC().Format("2006-01-02 15:04 UTC"))
		// the unearned advance: what the remaining frozen spans would have repaid
		if projected, err := clnt.EvalU64s(0, sources); err == nil {
			var unearned uint64
			for i, p := range projected {
				unearned += p * uint64(shares[i]) / 1000
			}
			glb.Infof("    advance lost if stopped now: about %s", util.Prox(unearned))
		} else {
			glb.Infof("    advance lost if stopped now: unknown (%v)", err)
		}
	}

	res, err := clnt.GetOutputsForControllerID(seqUTXO.ChainID[:], client.GetOutputsParams{
		LockType:   api.GetOutputsLockTypeTagAlongTarget,
		MaxOutputs: api.GetOutputsIterationCap,
	})
	pending := 0
	if err == nil {
		for _, o := range res.Outputs {
			// past its window the request is its sender's again, not the sequencer's to serve
			if o.ID.Slot()+consts.TagAlongSlots > currentSlot {
				pending++
			}
		}
		glb.Infof("    tag-alongs waiting:  %d", pending)
	} else {
		glb.Infof("    tag-alongs waiting:  unknown (%v)", err)
	}

	sd, _ := ledger.ParseSequencerData(seqUTXO.Output)
	switch {
	case frozenCount == 0 && pending == 0 && err == nil:
		glb.Infof("    nothing frozen and nothing waiting: the sequencer can be stopped at no loss")
	case !sd.FreezesNothing():
		glb.Infof("    to wind the sequencer down: proxi node seq set-params --max_frozen 0 (or --max_frozen_delegations 0)")
	}
}

// printBranchStanding tells whether the sequencer meets the bound the ledger sets on branches, the
// pre-branch zone and fresh freezes: its own balance, or, from library upgrade 7, its coverage (own
// balance plus frozen coverage). Under both, it keeps issuing milestones and taking tag-alongs.
func printBranchStanding(consts *txbuildercore.Constants, seqUTXO *ledger.OutputWithChainID) {
	own := seqUTXO.Output.TokenBalance()
	coverage := own + uint64(seqUTXO.Output.FrozenCoverage(0))
	glb.Infof("\n---- branching ----")
	if consts.MinSequencerCoverage > 0 {
		glb.Infof("    own balance %s (bound %s), coverage %s (bound %s)",
			util.Prox(own), util.Prox(consts.MinSequencerBalance), util.Prox(coverage), util.Prox(consts.MinSequencerCoverage))
	} else {
		glb.Infof("    own balance %s (bound %s)", util.Prox(own), util.Prox(consts.MinSequencerBalance))
	}
	if consts.QualifiesForBranch(own, coverage) {
		glb.Infof("    may branch and freeze delegations afresh")
	} else {
		glb.Infof("    under the bound: no branches and no fresh freezes; milestones and tag-alongs continue")
	}
	if consts.UpgradeIndex < 9 {
		return
	}
	// the branch lottery of library upgrade 9: where the capital sits against the efficient range
	lrb, _, err := glb.GetClient().GetLatestReliableBranch()
	if err != nil {
		glb.Infof("    (cannot read the latest reliable branch: %v)", err)
		return
	}
	c1 := txbuildercore.LotteryC1(lrb.Supply)
	const d = base.PROX
	marginal := float64(txbuildercore.LotteryCurve(coverage+d, c1)-txbuildercore.LotteryCurve(coverage, c1)) / float64(d)
	glb.Infof("    lottery capital %s, efficient range %s to %s, marginal efficiency %.2f",
		util.Prox(coverage), util.Prox(c1), util.Prox(2*c1), marginal)
	// the chance of passing the gate in a slot right after the latest reliable branch, at its
	// participation (kb/library_upgrade9.md, Annex A); the capital the ledger reads lags this one
	if theta, noGate := ledger.BranchGateThreshold(coverage, lrb.Supply, lrb.TotalCoverage, 0); noGate {
		glb.Infof("    eligibility: no gate at the current participation, every slot")
	} else {
		glb.Infof("    eligibility: about %.1f%% of slots", 100*min(1, float64(theta)/float64(1<<24)))
	}
	glb.Infof("    branch bonus: fixed %s on top of chain inflation (the bonus setting has no effect)", util.Prox(ledger.BranchBonus))
}

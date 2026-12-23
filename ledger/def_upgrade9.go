package ledger

import (
	"bytes"
	_ "embed"
	"encoding/binary"
	"fmt"
	"text/template"

	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/lunfardo314/proxima/util/vrf"
)

// Library upgrade 9: the branch lottery (kb/library_upgrade9.md). A fixed 1 PROX bonus on
// top of the branch output's chain inflation (invariant D10 of kb/dag_semantics.md), no
// sealed bid, the capital fields on every sequencer output, capital entering a slot by tick
// 102 (R1, R2), and, one 60-slot period after the upgrade, the eligibility gate in proportion to the
// branch's curved capital. Pure EasyFL, every function replacing one of the same name: no new
// symbol. Built on the library of upgrade 8.

//go:embed def/upgrade9.easyfl
var upgrade9Source string

// BranchGateOff removes the eligibility gate from the library when it is built. Test ledgers set
// it, since a small test network beside a bootstrap chain holding most of the supply would almost
// never have an eligible branch; a test of the gate itself keeps it on (WithProductionBranchGate).
var BranchGateOff bool

// BranchBonus is the fixed bonus of upgrade 9, in motes, paid on top of the branch output's
// chain inflation. It mirrors the library's _chosenBranchBonus.
const BranchBonus = 1_000_000

// LotteryStartOffset is how many slots after upgrade 9 the gate and the lottery start: one full
// period of the capital fields, so that every chain active since the upgrade has a period of fields
// the ledger checked when the first gated branch reads them (two-phase activation).
const LotteryStartOffset = CapitalPeriodSlots

// HasUpgrade9 tells whether the library carries upgrade 9. The upgrade adds no symbol to
// look up, so it reads the library's upgrade index: the upgrades folded into the genesis
// plus the position in the upgrade chain.
func (lib *Library) HasUpgrade9() bool {
	return lib.UpgradeIndex() >= 9
}

// Upgrade9Activation is the slot from which the library of slot carries upgrade 9: the slot of the
// first library in its upgrade chain that carries it, 0 when it is folded into the genesis. ok is
// false when the library does not carry it.
func (lib *Library) Upgrade9Activation() (slot uint32, ok bool) {
	if !lib.HasUpgrade9() {
		return 0, false
	}
	for l := lib; ; {
		ucd := l.UpgradeChainData()
		if ucd == nil || ucd.UpgradeSlot == 0 {
			return 0, true
		}
		prev := L(ucd.PrevUpgradeSlot)
		if !prev.HasUpgrade9() {
			return ucd.UpgradeSlot, true
		}
		l = prev
	}
}

// LotteryStarted tells whether the gate and the lottery of upgrade 9 apply at slot, the slot of
// this library: from LotteryStartOffset slots after the upgrade's activation.
func (lib *Library) LotteryStarted(slot uint32) bool {
	start, ok := lib.Upgrade9Activation()
	return ok && slot >= start+LotteryStartOffset
}

// BranchDrawFromProof is U, the first 8 bytes big-endian of the VRF output of the proof; ok is
// false for a malformed proof.
func BranchDrawFromProof(proof []byte) (uint64, bool) {
	beta, err := vrf.ProofToHash(proof)
	if err != nil || len(beta) < 8 {
		return 0, false
	}
	return binary.BigEndian.Uint64(beta[:8]), true
}

// BranchEligibleOn tells whether a branch at slot with draw u, extending the chain output chainPred
// on the parent stem parentStem, passes the gate of upgrade 9 with its lottery capital capped by
// capCap, the weight of the chain's output in the parent's state: the ledger's own test, with the
// cap the nodes apply when they rank it. True before the lottery starts, for the bootstrap chain
// and on a test ledger without the gate.
func BranchEligibleOn(u uint64, chainPred *OutputWithChainID, parentStem *OutputWithID, slot uint32, capCap uint64) bool {
	if chainPred.ChainID == base.BoostrapSequencerID {
		return true
	}
	passes, _ := BranchGateOn(u, chainPred, parentStem, slot, capCap)
	return passes
}

// BranchGateOn is the gate of BranchEligibleOn without the exemption of the bootstrap chain: whether
// the draw passes it, and whether the gate is at full strength on the parent: not loosened by low
// participation or an empty slot, and not off.
func BranchGateOn(u uint64, chainPred *OutputWithChainID, parentStem *OutputWithID, slot uint32, capCap uint64) (passes, fullStrength bool) {
	lib := L(slot)
	if BranchGateOff || !lib.LotteryStarted(slot) {
		return true, false
	}
	stem, ok := parentStem.Output.StemLock()
	if !ok {
		return false, false
	}
	upgradeSlot, _ := lib.Upgrade9Activation()
	x := min(NextLotteryCapital(chainPred, slot, upgradeSlot), capCap)
	var gap uint32
	if parentSlot := parentStem.ID.Slot(); slot > parentSlot+1 {
		gap = slot - parentSlot - 1
	}
	return BranchGatePasses(u, x, stem.TotalSupply, stem.TotalCoverage, gap),
		gap == 0 && BranchGateFullParticipation(stem.TotalSupply, stem.TotalCoverage)
}

// BuildUpgrade9LibraryAt returns the builder of upgrade 9 listed at slot: it applies the
// upgrade to the compiled JSON of the library before it, the activation slot, the lottery start
// and the test switch filled in, and returns the compiled JSON of the upgraded one. At slot 0
// the upgrade is folded into a genesis.
func BuildUpgrade9LibraryAt(slot uint32) func(prevJSON []byte) ([]byte, error) {
	return func(prevJSON []byte) ([]byte, error) {
		// the capital fields count periods from the upgrade's slot, so it must start one
		if slot%CapitalPeriodSlots != 0 {
			return nil, fmt.Errorf("upgrade 9 must be listed at the first slot of a %d-slot period, not at %d", CapitalPeriodSlots, slot)
		}
		var src bytes.Buffer
		err := template.Must(template.New("upgrade9").Parse(upgrade9Source)).Execute(&src, struct {
			UpgradeSlot      uint32
			LotteryStartSlot uint32
			GateOff          bool
		}{slot, slot + LotteryStartOffset, BranchGateOff})
		if err != nil {
			return nil, err
		}
		return buildUpgrade(prevJSON, "upgrade 9", src.String())
	}
}

package ledger

import (
	"bytes"
	_ "embed"
	"fmt"
	"text/template"

	"github.com/lunfardo314/proxima/util/vrf"
)

// Library upgrade 9: the branch lottery (kb/library_upgrade9.md). A fixed 1 PROX bonus on
// top of the branch output's chain inflation (invariant D10 of kb/dag_semantics.md), no
// sealed bid, the capital fields on every sequencer output, the eligibility gate on
// branches, and capital entering a slot by tick 102 (R1, R2). Pure EasyFL, every function
// replacing one of the same name: no new symbol. Built on the library of upgrade 8.

//go:embed def/upgrade9.easyfl
var upgrade9Source string

// BranchEligibilityGate is the gate of upgrade 9: a branch is valid only if bytes 8-15 of
// its stem's VRF output, read big-endian, are below it. ⌊2^64/3⌋, so a sequencer is
// eligible in about a third of the slots. It is filled into the library when the library is
// built and read by the sequencer to know whether it may branch. Test ledgers may set it to
// math.MaxUint64 before the ledger is built, so that small test networks always branch.
var BranchEligibilityGate uint64 = ProductionBranchEligibilityGate

// ProductionBranchEligibilityGate is ⌊2^64/3⌋, the gate of the network.
const ProductionBranchEligibilityGate uint64 = 0x5555555555555555

// BranchBonus is the fixed bonus of upgrade 9, in motes, paid on top of the branch output's
// chain inflation. It mirrors the library's _chosenBranchBonus.
const BranchBonus = 1_000_000

// HasUpgrade9 tells whether the library carries upgrade 9. The upgrade adds no symbol to
// look up, so it reads the library's upgrade index: the upgrades folded into the genesis
// plus the position in the upgrade chain.
func (lib *Library) HasUpgrade9() bool {
	return lib.UpgradeIndex() >= 9
}

// BranchEligible tells whether a branch whose stem carries the VRF output beta passes the
// gate of upgrade 9.
func BranchEligible(beta []byte) bool {
	if len(beta) < 16 {
		return false
	}
	var u2 uint64
	for _, b := range beta[8:16] {
		u2 = u2<<8 | uint64(b)
	}
	return u2 < BranchEligibilityGate
}

// BranchEligibleProof tells whether a branch whose stem carries the VRF proof passes the gate of
// upgrade 9.
func BranchEligibleProof(proof []byte) bool {
	beta, err := vrf.ProofToHash(proof)
	return err == nil && BranchEligible(beta)
}

// BuildUpgrade9LibraryAt returns the builder of upgrade 9 listed at slot: it applies the
// upgrade to the compiled JSON of the library before it, the activation slot and the gate
// filled in, and returns the compiled JSON of the upgraded one. At slot 0 the upgrade is
// folded into a genesis.
func BuildUpgrade9LibraryAt(slot uint32) func(prevJSON []byte) ([]byte, error) {
	return func(prevJSON []byte) ([]byte, error) {
		var src bytes.Buffer
		err := template.Must(template.New("upgrade9").Parse(upgrade9Source)).Execute(&src, struct {
			UpgradeSlot uint32
			Gate        string
		}{slot, fmt.Sprintf("0x%016x", BranchEligibilityGate)})
		if err != nil {
			return nil, err
		}
		return buildUpgrade(prevJSON, "upgrade 9", src.String())
	}
}

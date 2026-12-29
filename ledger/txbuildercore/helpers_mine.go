package txbuildercore

import (
	"encoding/binary"
	"fmt"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/easyfl/easyfl_util"
	"github.com/lunfardo314/proxima/ledger/base"
)

// MineLockName is the symbol of the fair-launch mine chain lock.
// Matches ledger/lock_mine.go.
const MineLockName = "mineLock"

// mineLockTemplate mirrors ledger.MineLockTemplate: args are (R, B, C, V, O).
const mineLockTemplate = MineLockName + "(z64/%d, z64/%d, z64/%d, z64/%d, z64/%d)"

// The payout options a transit declares on its successor's mine lock
// (kb/mine_payout_options.md): the covenant requires the matching reward
// layout and mints what the option takes.
const (
	MinePayoutOpening    = 1 // a sigLock output of MineOpeningAmountProx to the signer, plus the fee
	MinePayoutDelegation = 2 // a delegation origin of MineDelegationAmountProx with the signer as master, plus the fee
	MinePayoutFull       = 3 // one tag-along of A from the signer, any target, any request
)

// MineSettlementWindowTicks is the width of the settlement window at the end
// of a slot in which sequencers pick the canonical winner among the slot's
// mine transits (kb/mine_conflict_rule.md), counted back from the pre-branch
// consolidation zone. A miner's round for a slot ends where the window
// begins: a solution found later reaches no sequencer in time.
const MineSettlementWindowTicks = 16

// MineSettlementTick is the first tick of the settlement window in a slot: counted back
// from the last tick of the slot, as the sequencers settle (sequencer/task MineSettlementTick).
func (c *Constants) MineSettlementTick() byte {
	return byte(c.TicksPerSlot-1) - c.PreBranchConsolidationTicks - MineSettlementWindowTicks
}

// MineLockView is the wallet-side decoded mineLock at output element
// index 2 of the single mine chain UTXO. Mirrors ledger.MineLock
// field-for-field.
//
//	R  remaining mintable motes (decreases by A each transit)
//	B  current difficulty in bits
//	C  full slots in a row since the last harden
//	V  version of the miner that built the output; must equal the ledger's
//	   MinerVersion constant for the transit to be valid
//	O  payout option of the transit that produced the output: MinePayoutOpening,
//	   MinePayoutDelegation or MinePayoutFull; 0 on genesis
type MineLockView struct {
	R uint64
	B uint64
	C uint64
	V uint64
	O uint64
}

// NewMineLock emits the 5-arg mineLock bytecode. Byte-identical to
// ledger.NewMineLock(r, b, c, v, o).Bytes().
func (l *Library[any]) NewMineLock(r, b, c, v, o uint64) ([]byte, error) {
	return l.CompileExpression(fmt.Sprintf(mineLockTemplate, r, b, c, v, o))
}

// MineMintedAmount is what a transit stamped in slot with the given payout
// option mints: the full A, or the option's reward plus the inclusion fee.
// Mirrors _mineMinted in def/lock_mine.easyfl.
func (c *Constants) MineMintedAmount(option uint64, slot uint32) uint64 {
	if c.MineWorkIsTxID() {
		return c.MineAmountAtSlot(slot) // every transit mints the full A
	}
	switch option {
	case MinePayoutOpening:
		return c.MineOpeningAmountProx*c.SmallestAmountsPerBaseToken + c.MineTagAlongFee
	case MinePayoutDelegation:
		return c.MineDelegationAmountProx*c.SmallestAmountsPerBaseToken + c.MineTagAlongFee
	default:
		return c.MineAmountAtSlot(slot)
	}
}

// MineWorkIsTxID reports whether the mine proof of work under these constants is the
// transit's transaction ID, as from library upgrade 6 on (kb/library_upgrade6_mining.md),
// rather than a VRF output; the payout is then free and every transit mints A.
func (c *Constants) MineWorkIsTxID() bool {
	return c.UpgradeIndex >= TxVersionSignerBoundID
}

// ParseMineLock decodes mineLock bytecode. Pure byte parse — no eval.
// Mirrors ledger.MineLockFromBytesWithLib.
func (l *Library[any]) ParseMineLock(data []byte) (*MineLockView, error) {
	sym, _, args, err := l.ParseBytecodeOneLevel(data, 5)
	if err != nil {
		return nil, fmt.Errorf("ParseMineLock: %w", err)
	}
	if !l.SameFunction(sym, MineLockName) {
		return nil, fmt.Errorf("ParseMineLock: expected %s, got %s", MineLockName, sym)
	}
	ret := &MineLockView{}
	if ret.R, err = easyfl_util.Uint64FromBytes(easyfl.StripDataPrefix(args[0])); err != nil {
		return nil, fmt.Errorf("ParseMineLock: R: %w", err)
	}
	if ret.B, err = easyfl_util.Uint64FromBytes(easyfl.StripDataPrefix(args[1])); err != nil {
		return nil, fmt.Errorf("ParseMineLock: B: %w", err)
	}
	if ret.C, err = easyfl_util.Uint64FromBytes(easyfl.StripDataPrefix(args[2])); err != nil {
		return nil, fmt.Errorf("ParseMineLock: C: %w", err)
	}
	if ret.V, err = easyfl_util.Uint64FromBytes(easyfl.StripDataPrefix(args[3])); err != nil {
		return nil, fmt.Errorf("ParseMineLock: V: %w", err)
	}
	if ret.O, err = easyfl_util.Uint64FromBytes(easyfl.StripDataPrefix(args[4])); err != nil {
		return nil, fmt.Errorf("ParseMineLock: O: %w", err)
	}
	return ret, nil
}

// MineAmountAtSlot mirrors _mineAmountAtSlot in def/lock_mine.easyfl: the amount
// A minted by a transit landing in the given slot. Flat at MineAmountBase up to
// and including MineRampStartSlot, then growing by MineAmountPerSlot per slot.
// Callers must pass the SUCCESSOR slot, since that is the transaction the
// constraint validates.
func (c *Constants) MineAmountAtSlot(slot uint32) uint64 {
	if slot <= c.MineRampStartSlot {
		return c.MineAmountBase
	}
	return c.MineAmountBase + uint64(slot-c.MineRampStartSlot)*c.MineAmountPerSlot
}

// MineRequiredK mirrors _mineRequiredK in def/lock_mine.easyfl: the difficulty a
// transit at gap M = succSlot - predSlot must satisfy, K = max(B - (M - P), E).
// At the minimum pace M = P it is the full B; each extra slot of pace eases one
// bit, floored at the floor difficulty E. The caller only mines transits with
// gap >= P (the pace floor the constraint enforces), matching the mirror. This
// pace-relieved K also doubles as the liveness valve: K falls to E as the gap
// grows, so however far B sits above the network hashrate a big enough gap is
// always solvable and the chain can never wedge on difficulty.
//
// B below the floor, possible when a library upgrade raises it, gives the floor.
func (c *Constants) MineRequiredK(b uint64, gap uint64) uint64 {
	var relief uint64
	if gap > c.MineMinPace {
		relief = gap - c.MineMinPace
	}
	if b <= c.MineFloorDifficulty+relief {
		return c.MineFloorDifficulty
	}
	return b - relief
}

// MineRetarget mirrors the mineLock retarget (_mineAdjustedB and
// _mineAdjustedC in def/lock_mine.easyfl): the difficulty and the full-slot
// count the successor must carry, from the single last gap
// M = succSlot - predSlot.
//
// Both are held while the predecessor is the genesis mine output (slot 0),
// whose gap against a real successor slot is meaningless. A full slot (gap 1)
// counts one more; when the count reaches MineHardenAfter the difficulty
// hardens one bit, clamped at the ceiling, and the count restarts. Empty slots
// (gap 2 or more) ease one bit each, floored, and leave the count as it is.
func (c *Constants) MineRetarget(predB, predC uint64, predSlot, succSlot uint32) (b, count uint64) {
	// a same-slot successor is below the minimum pace and never valid; held
	// rather than computed, so no caller sees an underflow
	if predSlot == 0 || succSlot <= predSlot {
		return predB, predC
	}
	gap := uint64(succSlot - predSlot)
	if gap == 1 {
		if predC+1 == c.MineHardenAfter {
			return min(predB+1, c.MineMaxDifficulty), 0
		}
		return predB, predC + 1
	}
	if predB <= c.MineFloorDifficulty+gap-1 {
		return c.MineFloorDifficulty, predC
	}
	return predB - (gap - 1), predC
}

// Mine proof of work, as mineLock reads it from the consumed mine output's
// unlock parameters at the lock element: an ECVRF proof (RFC 9381,
// Gamma || c || s) followed by the nonce. The VRF message binds the work to
// one transit and one target slot. The wallet side needs only the byte layout;
// proving and verifying live in util/vrf, which stays out of this package.
const (
	MineVRFProofLen     = 80
	MineNonceLen        = 8
	MineUnlockParamsLen = MineVRFProofLen + MineNonceLen
)

// MineVRFMessage is alpha = predecessor output ID || slot (4 bytes big-endian,
// as EasyFL txSlot returns it) || nonce.
func MineVRFMessage(pred base.OutputID, slot uint32, nonce [MineNonceLen]byte) []byte {
	ret := make([]byte, 0, base.OutputIDLength+4+MineNonceLen)
	ret = append(ret, pred[:]...)
	ret = binary.BigEndian.AppendUint32(ret, slot)
	return append(ret, nonce[:]...)
}

// MineUnlockParams packs proof || nonce for the mine output's lock element.
func MineUnlockParams(proof []byte, nonce [MineNonceLen]byte) []byte {
	if len(proof) != MineVRFProofLen {
		panic(fmt.Sprintf("MineUnlockParams: proof must be %d bytes, got %d", MineVRFProofLen, len(proof)))
	}
	return append(append(make([]byte, 0, MineUnlockParamsLen), proof...), nonce[:]...)
}

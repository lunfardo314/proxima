package ledger

import (
	"encoding/binary"
	"fmt"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/easyfl/tuples"
	"github.com/lunfardo314/proxima/ledger/base"
	"golang.org/x/crypto/blake2b"
)

// The extension element of a sequencer output (library upgrade 7), at SeqExtensionFixedIndex:
// inline data holding a serialized tuple, so later upgrades can add elements enforced in
// EasyFL without changing the output's layout. Element 0 is the bid commitment.

// BidCommitmentSize is the size of the sealed-bid commitment: the first 20 bytes of the hash.
const BidCommitmentSize = 20

// BidCommitment is the commitment to a branch bonus, as the ledger recomputes it when the
// branch reveals the bonus and the salt: the first 20 bytes of blake2b-256(bonus || salt),
// the bonus as 8 bytes big-endian.
func BidCommitment(bonus uint64, salt [8]byte) []byte {
	var buf [16]byte
	binary.BigEndian.PutUint64(buf[:8], bonus)
	copy(buf[8:], salt[:])
	h := blake2b.Sum256(buf[:])
	return h[:BidCommitmentSize]
}

// SeqExtensionBytecode is the extension element of a chain origin: element 0 (the bid commitment
// of upgrade 7, 20 bytes, or nil for none) and the capital fields of library upgrade 9, zero for an
// origin.
func SeqExtensionBytecode(commitment []byte) []byte {
	return SeqExtensionWithCapitalBytecode(commitment, SeqCapitalFields{})
}

// SeqCapitalFields are elements 1 and 2 of the extension tuple (library upgrade 9): M1, the least
// weight the chain held since the start of the current 60-slot period, and M0, the same since the
// start of the previous one.
type SeqCapitalFields struct {
	M1, M0 uint64
}

// SeqExtensionWithCapitalBytecode is the extension element with element 0 and the capital fields.
// Element 0 is the bid commitment before upgrade 9; from it, empty, except on the sequencer output
// of a branch, where it is the branch's lottery capital (LotteryCapitalBytes).
func SeqExtensionWithCapitalBytecode(elem0 []byte, f SeqCapitalFields) []byte {
	t := tuples.EmptyTupleEditable(256)
	t.MustPush(elem0)
	var m1, m0 [8]byte
	binary.BigEndian.PutUint64(m1[:], f.M1)
	binary.BigEndian.PutUint64(m0[:], f.M0)
	t.MustPush(m1[:])
	t.MustPush(m0[:])
	return easyfl.InlineDataBytecode(t.Tuple().Bytes())
}

// LotteryCapitalBytes is element 0 of a branch's sequencer output: its lottery capital, 8 bytes.
func LotteryCapitalBytes(x uint64) []byte {
	var ret [8]byte
	binary.BigEndian.PutUint64(ret[:], x)
	return ret[:]
}

func seqExtensionTuple(o *Output) (*tuples.Tuple, bool) {
	if o.NumElements() <= SeqExtensionFixedIndex {
		return nil, false
	}
	t, err := tuples.TupleFromBytes(easyfl.StripDataPrefix(o.MustConstraintAt(SeqExtensionFixedIndex)), 256)
	return t, err == nil
}

// SeqCapitalFieldsOf returns the capital fields of a sequencer output; ok is false when the
// output carries none (made before library upgrade 9).
func SeqCapitalFieldsOf(o *Output) (ret SeqCapitalFields, ok bool) {
	t, ok := seqExtensionTuple(o)
	if !ok || t.NumElements() < 3 {
		return ret, false
	}
	m1, m0 := t.MustAt(1), t.MustAt(2)
	if len(m1) != 8 || len(m0) != 8 {
		return ret, false
	}
	return SeqCapitalFields{M1: binary.BigEndian.Uint64(m1), M0: binary.BigEndian.Uint64(m0)}, true
}

// SeqOutputWeight is w_t of library upgrade 9: the chain output's balance plus its frozen coverage
// at the epoch of slot txSlot, 0 beyond its frozen span. A freeze that ran out before txSlot no
// longer counts.
func SeqOutputWeight(o *OutputWithChainID, txSlot uint32) uint64 {
	return o.Output.TokenBalance() + uint64(max(o.AdjustedFrozenCoverage(base.MaximumTime(base.T(txSlot, 0), o.ID.Timestamp())), 0))
}

// CapitalPeriodSlots is the length of the periods of the capital fields: the 60-slot windows of
// library upgrade 5 (constControllerChangeSlots), in which a sequencer chain may change its key.
const CapitalPeriodSlots = 60

// checkedCapitalFields are the fields of a chain predecessor as the ledger reads them: ok only on an
// output of upgrade 9's slot or later, the fields before it being unchecked.
func checkedCapitalFields(pred *OutputWithChainID, upgradeSlot uint32) (SeqCapitalFields, bool) {
	if pred.ID.Slot() < upgradeSlot {
		return SeqCapitalFields{}, false
	}
	return SeqCapitalFieldsOf(pred.Output)
}

// periodBoundaries is the number of 60-slot periods started after the predecessor's slot, up to and
// including txSlot.
func periodBoundaries(pred *OutputWithChainID, txSlot uint32) uint32 {
	return txSlot/CapitalPeriodSlots - pred.ID.Slot()/CapitalPeriodSlots
}

// NextSeqCapitalFields are the capital fields a sequencer output must carry (_seqExtensionShape),
// given its chain predecessor pred (nil for a chain origin), the slot of the transaction, the
// output's own weight (its balance plus its frozen coverage of the current epoch), whether it moves
// to another key than the transaction's signer, and upgradeSlot, the activation slot of upgrade 9.
func NextSeqCapitalFields(pred *OutputWithChainID, txSlot uint32, selfWeight uint64, keyChange bool, upgradeSlot uint32) SeqCapitalFields {
	if pred == nil {
		return SeqCapitalFields{}
	}
	m := min(SeqOutputWeight(pred, txSlot), selfWeight)
	prev, checked := checkedCapitalFields(pred, upgradeSlot)
	if keyChange || !checked {
		return SeqCapitalFields{M1: m}
	}
	switch periodBoundaries(pred, txSlot) {
	case 0:
		return SeqCapitalFields{M1: min(prev.M1, m), M0: min(prev.M0, m)}
	case 1:
		return SeqCapitalFields{M1: m, M0: min(prev.M1, m)}
	default:
		return SeqCapitalFields{M1: m, M0: m}
	}
}

// NextLotteryCapital is the lottery capital the ledger requires of a branch of slot txSlot extending
// pred: the least the chain held since the start of the period before the branch's, and no more than
// pred's weight now; 0 when pred carries no checked fields.
func NextLotteryCapital(pred *OutputWithChainID, txSlot uint32, upgradeSlot uint32) uint64 {
	prev, checked := checkedCapitalFields(pred, upgradeSlot)
	if !checked {
		return 0
	}
	w := SeqOutputWeight(pred, txSlot)
	switch periodBoundaries(pred, txSlot) {
	case 0:
		return min(prev.M0, w)
	case 1:
		return min(prev.M1, w)
	default:
		return w
	}
}

// LotteryCapital is the capital a branch weighs with in the lottery of library upgrade 9, as the
// ledger recorded it in element 0 of the branch's sequencer output; 0 without it.
func LotteryCapital(branchSeqOut *Output) uint64 {
	t, ok := seqExtensionTuple(branchSeqOut)
	if !ok || t.NumElements() < 1 {
		return 0
	}
	if e := t.MustAt(0); len(e) == 8 {
		return binary.BigEndian.Uint64(e)
	}
	return 0
}

// SeqBidCommitment returns element 0 of the output's extension element: the bid commitment,
// empty for no bid. An error means the output carries no well-formed extension element.
func SeqBidCommitment(o *Output) ([]byte, error) {
	if o.NumElements() <= SeqExtensionFixedIndex {
		return nil, fmt.Errorf("SeqBidCommitment: the output carries no extension element")
	}
	t, err := tuples.TupleFromBytes(easyfl.StripDataPrefix(o.MustConstraintAt(SeqExtensionFixedIndex)), 256)
	if err != nil {
		return nil, fmt.Errorf("SeqBidCommitment: %w", err)
	}
	if t.NumElements() == 0 {
		return nil, fmt.Errorf("SeqBidCommitment: the extension element holds no commitment")
	}
	return t.MustAt(0), nil
}

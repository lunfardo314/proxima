package ledger

import (
	"encoding/binary"
	"fmt"

	"github.com/lunfardo314/easyfl"
	"github.com/lunfardo314/easyfl/tuples"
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

// SeqExtensionBytecode is the extension element of a chain origin: the commitment (20 bytes, or
// nil for no bid) and the capital fields of library upgrade 9, all zero for an origin.
func SeqExtensionBytecode(commitment []byte) []byte {
	return SeqExtensionWithCapitalBytecode(commitment, SeqCapitalFields{})
}

// SeqCapitalFields are elements 1-3 of the extension tuple (library upgrade 9): E1, the
// inflatable amount of the output the chain entered the current slot from; E2, the same of the
// chain's previous slot of activity; Branch, whether the chain entered the current slot
// through its own branch.
type SeqCapitalFields struct {
	E1, E2 uint64
	Branch bool
}

// SeqExtensionWithCapitalBytecode is the extension element with the commitment and the
// capital fields.
func SeqExtensionWithCapitalBytecode(commitment []byte, f SeqCapitalFields) []byte {
	t := tuples.EmptyTupleEditable(256)
	t.MustPush(commitment)
	var e1, e2 [8]byte
	binary.BigEndian.PutUint64(e1[:], f.E1)
	binary.BigEndian.PutUint64(e2[:], f.E2)
	t.MustPush(e1[:])
	t.MustPush(e2[:])
	flag := byte(0)
	if f.Branch {
		flag = 1
	}
	t.MustPush([]byte{flag})
	return easyfl.InlineDataBytecode(t.Tuple().Bytes())
}

// SeqCapitalFieldsOf returns the capital fields of a sequencer output; ok is false when the
// output carries none (made before library upgrade 9), which the ledger reads as zeros.
func SeqCapitalFieldsOf(o *Output) (ret SeqCapitalFields, ok bool) {
	if o.NumElements() <= SeqExtensionFixedIndex {
		return
	}
	t, err := tuples.TupleFromBytes(easyfl.StripDataPrefix(o.MustConstraintAt(SeqExtensionFixedIndex)), 256)
	if err != nil || t.NumElements() < 4 {
		return
	}
	e1, e2, flag := t.MustAt(1), t.MustAt(2), t.MustAt(3)
	if len(e1) != 8 || len(e2) != 8 || len(flag) != 1 {
		return
	}
	return SeqCapitalFields{
		E1:     binary.BigEndian.Uint64(e1),
		E2:     binary.BigEndian.Uint64(e2),
		Branch: flag[0] != 0,
	}, true
}

// NextSeqCapitalFields are the capital fields a sequencer output must carry, given its chain
// predecessor pred (slot predSlot), the slot of the transaction and whether it is a branch:
// copied from pred within a slot, set when the chain enters a new slot (_seqExtensionShape).
// A branch records its lottery capital as E2.
func NextSeqCapitalFields(pred *Output, predSlot, txSlot uint32, branch bool) SeqCapitalFields {
	prev, _ := SeqCapitalFieldsOf(pred)
	if predSlot == txSlot {
		return prev
	}
	ret := SeqCapitalFields{
		E1:     pred.TokenBalance() + uint64(pred.FrozenCoverage(0)),
		E2:     prev.E1,
		Branch: branch,
	}
	if branch {
		ret.E2 = 0
		if !prev.Branch {
			ret.E2 = min(prev.E1, prev.E2)
		}
	}
	return ret
}

// LotteryCapital is the capital a branch weighs with in the lottery of library upgrade 9,
// recorded by the ledger as E2 of the branch's sequencer output: the smaller of the chain's
// capital at its last two entries into a slot, or 0 when the chain entered its predecessor's
// slot through its own branch (the previous winner sits out). 0 without the fields.
func LotteryCapital(branchSeqOut *Output) uint64 {
	f, _ := SeqCapitalFieldsOf(branchSeqOut)
	return f.E2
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

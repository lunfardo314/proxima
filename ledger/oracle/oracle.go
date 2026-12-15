// Package oracle implements the oracle data of a branch (kb/oracle_data.md): the declared set of one
// sequencer output, the per-branch table key -> (sequencer -> value) ranked by declaring capital and
// cut to a size bound, its serialization and its commitment. Pure functions: nothing here reads the
// ledger singleton, so the node, the sequencer, proxi and the dagstore compute the same bytes.
package oracle

import (
	"bytes"
	"cmp"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/lunfardo314/easyfl/tuples"
	"github.com/lunfardo314/proxima/ledger/base"
	"golang.org/x/crypto/blake2b"
)

const (
	// Version is the first byte of the serialized oracle data.
	Version = byte(1)
	// MaxKeyLen bounds a key; keys are printable ASCII, 0x21 to 0x7E.
	MaxKeyLen = 8
	// MaxValueLen bounds a value; values are any bytes.
	MaxValueLen = 255
	// MaxDeclarationElements is the parse limit of a declaration. It is part of the canonical rule:
	// under another limit a long declaration would parse on one node and not on another.
	MaxDeclarationElements = 256
	// MaxDataSize is the bound C on the serialized oracle data, version byte included.
	MaxDataSize = 32 * 1024
	// PrefixLen is the length of the chain ID prefix naming a sequencer in the table.
	PrefixLen = 8
	// CommitmentSize is the size of a non-empty commitment.
	CommitmentSize = 32
)

type (
	// Pair is one declared key/value pair.
	Pair struct {
		Key, Value []byte
	}

	// Prefix names a sequencer in the table: the first PrefixLen bytes of its chain ID.
	Prefix [PrefixLen]byte

	// Declaration is what one sequencer declared in a branch's delta, with the capital of the
	// sequencer output it comes from: Capital is balance plus frozen coverage, OwnCapital the
	// balance alone.
	Declaration struct {
		SequencerID base.ChainID
		Pairs       []Pair
		Capital     uint64
		OwnCapital  uint64
	}

	// Entry is one sequencer's value of a key, the sequencer named by its index in the dictionary.
	Entry struct {
		Index uint16
		Value []byte
	}

	// KeyValues is one key of the table with its entries, ascending by index.
	KeyValues struct {
		Key     []byte
		Entries []Entry
	}

	// Data is the oracle data of a branch: the dictionary of sequencer prefixes, ascending by full
	// chain ID, and the keys in rank order. The zero value, no keys, is empty oracle data.
	Data struct {
		Dictionary []Prefix
		Keys       []KeyValues
	}
)

// PrefixOf is the table name of a sequencer.
func PrefixOf(id base.ChainID) (ret Prefix) {
	copy(ret[:], id[:PrefixLen])
	return
}

// ValidKey is whether k may be declared: 1 to MaxKeyLen printable ASCII characters.
func ValidKey(k []byte) bool {
	if len(k) == 0 || len(k) > MaxKeyLen {
		return false
	}
	for _, c := range k {
		if c < 0x21 || c > 0x7E {
			return false
		}
	}
	return true
}

// ValidValue is whether v may be declared: 1 to MaxValueLen bytes.
func ValidValue(v []byte) bool {
	return len(v) > 0 && len(v) <= MaxValueLen
}

// DeclaredSet is the canonical rule: the pairs of a declaration as every node reads them. Pairs that
// do not parse or are out of bounds are dropped, the rest are sorted by key || 0x00 || value, and of
// pairs sharing a key only the greatest is kept. Anything that does not parse is an empty set.
func DeclaredSet(declaration []byte) []Pair {
	if len(declaration) == 0 {
		return nil
	}
	t, err := tuples.TupleFromBytes(declaration, MaxDeclarationElements)
	if err != nil {
		return nil
	}
	elems := make([][]byte, 0, t.NumElements())
	t.ForEach(func(_ int, el []byte) bool {
		if i := bytes.IndexByte(el, 0); i >= 0 && ValidKey(el[:i]) && ValidValue(el[i+1:]) {
			elems = append(elems, el)
		}
		return true
	})
	slices.SortFunc(elems, bytes.Compare)
	ret := make([]Pair, 0, len(elems))
	for i, el := range elems {
		k := el[:bytes.IndexByte(el, 0)]
		if i+1 < len(elems) && bytes.HasPrefix(elems[i+1], append(k[:len(k):len(k)], 0)) {
			continue // a greater pair with the same key follows
		}
		ret = append(ret, Pair{Key: k, Value: el[len(k)+1:]})
	}
	return ret
}

// EncodeDeclaration is the declaration a builder writes for pairs: their declared set, already
// canonical, as a tuple. Nil for an empty set.
func EncodeDeclaration(pairs []Pair) []byte {
	elems := make([][]byte, 0, len(pairs))
	for _, p := range pairs {
		elems = append(elems, slices.Concat(p.Key, []byte{0}, p.Value))
	}
	set := DeclaredSet(tuples.MakeTupleFromDataElements(elems...).Bytes())
	if len(set) == 0 {
		return nil
	}
	elems = elems[:0]
	for _, p := range set {
		elems = append(elems, slices.Concat(p.Key, []byte{0}, p.Value))
	}
	return tuples.MakeTupleFromDataElements(elems...).Bytes()
}

// Build is the oracle data of a branch from the declarations of its delta, one per sequencer with a
// non-empty declared set: sequencers sharing a prefix leave only the greatest chain ID, keys are
// ranked by declaring capital, then own capital, then key bytes, and the ranked list is cut where the
// serialization would exceed MaxDataSize. The result is empty when nothing is declared or when the
// top-ranked key alone does not fit. The size is that of version 1, the format nodes produce.
func Build(decls []Declaration) *Data {
	return build(decls, sizeV1)
}

// keyRank is one key in the ranking, with the sizes the cut needs.
type keyRank struct {
	key                   string
	capital, owned        uint64
	values                map[*Declaration][]byte
	v1Size                int // its key tuple in version 1
	maxValue, totalValues int // its longest value and the sum of its value lengths
}

// build ranks the keys and cuts the ranking where size, the serialized size of the kept keys with
// m sequencers in the dictionary, would exceed MaxDataSize.
func build(decls []Declaration, size func(kept []*keyRank, m int) int) *Data {
	// one sequencer per prefix: the greatest full chain ID
	byPrefix := make(map[Prefix]*Declaration)
	for i := range decls {
		d := &decls[i]
		if len(d.Pairs) == 0 {
			continue
		}
		p := PrefixOf(d.SequencerID)
		if cur := byPrefix[p]; cur == nil || bytes.Compare(d.SequencerID[:], cur.SequencerID[:]) > 0 {
			byPrefix[p] = d
		}
	}
	ranks := make(map[string]*keyRank)
	for _, d := range byPrefix {
		for _, p := range d.Pairs {
			r := ranks[string(p.Key)]
			if r == nil {
				r = &keyRank{key: string(p.Key), values: make(map[*Declaration][]byte)}
				ranks[r.key] = r
			}
			r.capital = addSaturating(r.capital, d.Capital)
			r.owned = addSaturating(r.owned, d.OwnCapital)
			r.values[d] = p.Value
		}
	}
	ranked := make([]*keyRank, 0, len(ranks))
	for _, r := range ranks {
		r.v1Size = keyTupleSize(r.key, r.values)
		for _, v := range r.values {
			r.maxValue = max(r.maxValue, len(v))
			r.totalValues += len(v)
		}
		ranked = append(ranked, r)
	}
	slices.SortFunc(ranked, func(a, b *keyRank) int {
		if c := cmp.Compare(b.capital, a.capital); c != 0 {
			return c
		}
		if c := cmp.Compare(b.owned, a.owned); c != 0 {
			return c
		}
		return cmp.Compare(a.key, b.key)
	})

	// the cut: keys are added in rank order while the exact serialized size stays within the bound
	members := make(map[*Declaration]struct{})
	var kept []*keyRank
	for _, r := range ranked {
		newMembers := 0
		for d := range r.values {
			if _, ok := members[d]; !ok {
				newMembers++
			}
		}
		if size(append(kept[:len(kept):len(kept)], r), len(members)+newMembers) > MaxDataSize {
			break
		}
		for d := range r.values {
			members[d] = struct{}{}
		}
		kept = append(kept, r)
	}
	if len(kept) == 0 {
		return &Data{}
	}

	dict := make([]*Declaration, 0, len(members))
	for d := range members {
		dict = append(dict, d)
	}
	slices.SortFunc(dict, func(a, b *Declaration) int { return bytes.Compare(a.SequencerID[:], b.SequencerID[:]) })
	index := make(map[*Declaration]uint16, len(dict))
	ret := &Data{Dictionary: make([]Prefix, len(dict))}
	for i, d := range dict {
		index[d] = uint16(i)
		ret.Dictionary[i] = PrefixOf(d.SequencerID)
	}
	for _, r := range kept {
		kv := KeyValues{Key: []byte(r.key)}
		for d, v := range r.values {
			kv.Entries = append(kv.Entries, Entry{Index: index[d], Value: v})
		}
		slices.SortFunc(kv.Entries, func(a, b Entry) int { return cmp.Compare(a.Index, b.Index) })
		ret.Keys = append(ret.Keys, kv)
	}
	return ret
}

// IsEmpty is whether the oracle data holds no key.
func (d *Data) IsEmpty() bool {
	return d == nil || len(d.Keys) == 0
}

// Bytes is the serialization: the version byte, then tuple(dictionary, key tuples...). Nil when empty.
func (d *Data) Bytes() []byte {
	if d.IsEmpty() {
		return nil
	}
	dict := make([][]byte, len(d.Dictionary))
	for i := range d.Dictionary {
		dict[i] = d.Dictionary[i][:]
	}
	elems := [][]byte{tuples.MakeTupleFromDataElements(dict...).Bytes()}
	for _, kv := range d.Keys {
		k := make([][]byte, 0, 1+len(kv.Entries))
		k = append(k, kv.Key)
		for _, e := range kv.Entries {
			k = append(k, append(binary.BigEndian.AppendUint16(nil, e.Index), e.Value...))
		}
		elems = append(elems, tuples.MakeTupleFromDataElements(k...).Bytes())
	}
	return append([]byte{Version}, tuples.MakeTupleFromDataElements(elems...).Bytes()...)
}

// Commitment is the commitment to the oracle data: blake2b-256 of the serialization, nil when empty.
func (d *Data) Commitment() []byte {
	return Commitment(d.Bytes())
}

// Commitment is the commitment to serialized oracle data, nil for empty.
func Commitment(data []byte) []byte {
	if len(data) == 0 {
		return nil
	}
	h := blake2b.Sum256(data)
	return h[:]
}

// ErrUnknownVersion is returned by Parse for a version it does not know: such oracle data is
// unreadable, which is not a commitment mismatch.
var ErrUnknownVersion = errors.New("oracle data: unknown version")

// Parse reads serialized oracle data. It checks the structure, not the commitment.
func Parse(data []byte) (*Data, error) {
	if len(data) == 0 {
		return &Data{}, nil
	}
	if data[0] != Version {
		return nil, fmt.Errorf("%w %d", ErrUnknownVersion, data[0])
	}
	t, err := tuples.TupleFromBytes(data[1:])
	if err != nil || t.NumElements() < 2 {
		return nil, fmt.Errorf("oracle data: malformed: %v", err)
	}
	dt, err := tuples.TupleFromBytes(t.MustAt(0))
	if err != nil || dt.NumElements() == 0 {
		return nil, fmt.Errorf("oracle data: malformed dictionary: %v", err)
	}
	ret := &Data{Dictionary: make([]Prefix, dt.NumElements())}
	dt.ForEach(func(i int, p []byte) bool {
		if len(p) != PrefixLen {
			err = errors.New("oracle data: wrong prefix length")
			return false
		}
		copy(ret.Dictionary[i][:], p)
		return true
	})
	if err != nil {
		return nil, err
	}
	for i := 1; i < t.NumElements(); i++ {
		kt, err := tuples.TupleFromBytes(t.MustAt(i))
		if err != nil || kt.NumElements() < 2 || !ValidKey(kt.MustAt(0)) {
			return nil, fmt.Errorf("oracle data: malformed key tuple %d", i)
		}
		kv := KeyValues{Key: kt.MustAt(0)}
		for j := 1; j < kt.NumElements(); j++ {
			e := kt.MustAt(j)
			if len(e) < 3 || !ValidValue(e[2:]) {
				return nil, fmt.Errorf("oracle data: malformed entry in key tuple %d", i)
			}
			idx := binary.BigEndian.Uint16(e[:2])
			if int(idx) >= len(ret.Dictionary) {
				return nil, fmt.Errorf("oracle data: index %d out of the dictionary", idx)
			}
			kv.Entries = append(kv.Entries, Entry{Index: idx, Value: e[2:]})
		}
		ret.Keys = append(ret.Keys, kv)
	}
	return ret, nil
}

// lenWidth is the element-length width the tuples encoding picks for a longest element of n bytes.
func lenWidth(n int) int {
	switch {
	case n > math.MaxUint16:
		return 4
	case n > math.MaxUint8:
		return 2
	case n > 0:
		return 1
	}
	return 0
}

// tupleSize is the encoded size of a tuple of n elements, the longest maxLen bytes, total bytes in all.
func tupleSize(n, maxLen, total int) int {
	return 2 + n*lenWidth(maxLen) + total
}

// sizeV1 is the size of version 1 serialized oracle data holding kept, with m sequencers.
func sizeV1(kept []*keyRank, m int) int {
	dLen := dictionarySize(m)
	maxElem, total := dLen, dLen
	for _, r := range kept {
		maxElem = max(maxElem, r.v1Size)
		total += r.v1Size
	}
	return 1 + tupleSize(1+len(kept), maxElem, total)
}

func dictionarySize(m int) int {
	return tupleSize(m, PrefixLen, m*PrefixLen)
}

func keyTupleSize[T comparable](key string, values map[T][]byte) int {
	maxLen, total := len(key), len(key)
	for _, v := range values {
		maxLen = max(maxLen, 2+len(v))
		total += 2 + len(v)
	}
	return tupleSize(1+len(values), maxLen, total)
}

func addSaturating(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

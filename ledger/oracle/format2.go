package oracle

import (
	"bytes"
	"errors"
	"fmt"

	"github.com/lunfardo314/easyfl/tuples"
)

// Serialization version 2 (kb/oracle_data.md): the version byte 2, then a tuple tree of fixed depth,
//
//	tuple( D, tuple( V_1, ..., V_j ) ),  V_k = tuple( key_k, value_k1, ..., value_km )
//
// with D the dictionary of prefixes and value_ki the value of the i-th sequencer of D under key_k, an
// empty element when it has none. The commitment is the root H(H(D) || H(V_1) || ... || H(V_j)),
// H blake2b-192, so one key's values are provable with the other keys' hashes. Built and tested, not
// produced by nodes: version 1 stays the format until a release sets the slot that switches to it.

const (
	// Version2 is the first byte of version 2 serialized oracle data.
	Version2 = byte(2)
	// RootSize is the size of a version 2 commitment and of every hash in its tree.
	RootSize = 24
	// maxTupleElements is the element limit every version 2 tuple is read with.
	maxTupleElements = 16383
)

// BuildV2 is Build with the cut measured on version 2.
func BuildV2(decls []Declaration) *Data {
	return build(decls, sizeV2)
}

// sizeV2 is the size of version 2 serialized oracle data holding kept, with m sequencers: each V_k
// has 1 + m elements, an empty one costing its length byte only.
func sizeV2(kept []*keyRank, m int) int {
	dLen := dictionarySize(m)
	maxV, totalV := 0, 0
	for _, r := range kept {
		vk := tupleSize(1+m, max(len(r.key), r.maxValue), len(r.key)+r.totalValues)
		maxV = max(maxV, vk)
		totalV += vk
	}
	vLen := tupleSize(len(kept), maxV, totalV)
	return 1 + tupleSize(2, max(dLen, vLen), dLen+vLen)
}

// treeV2 is the dictionary and the key tuples of version 2, serialized.
func (d *Data) treeV2() (dict []byte, keys [][]byte) {
	prefixes := make([][]byte, len(d.Dictionary))
	for i := range d.Dictionary {
		prefixes[i] = d.Dictionary[i][:]
	}
	dict = tuples.MakeTupleFromDataElements(prefixes...).Bytes()
	keys = make([][]byte, len(d.Keys))
	for k, kv := range d.Keys {
		elems := make([][]byte, 1+len(d.Dictionary))
		elems[0] = kv.Key
		for i := 1; i < len(elems); i++ {
			elems[i] = []byte{}
		}
		for _, e := range kv.Entries {
			elems[1+int(e.Index)] = e.Value
		}
		keys[k] = tuples.MakeTupleFromDataElements(elems...).Bytes()
	}
	return
}

// BytesV2 is the version 2 serialization: the version byte, then the tree. Nil when empty.
func (d *Data) BytesV2() []byte {
	if d.IsEmpty() {
		return nil
	}
	dict, keys := d.treeV2()
	tree := tuples.MakeTupleFromDataElements(dict, tuples.MakeTupleFromDataElements(keys...).Bytes()).Bytes()
	return append([]byte{Version2}, tree...)
}

// RootV2 is the version 2 commitment, nil when empty.
func (d *Data) RootV2() []byte {
	if d.IsEmpty() {
		return nil
	}
	dict, keys := d.treeV2()
	return tuples.MerkleRoot(RootSize, append([][]byte{dict}, keys...)...)
}

// RootV2Of is the commitment to version 2 serialized oracle data, nil for empty. It checks the
// structure first, so a root is only ever computed over a well-formed tree.
func RootV2Of(data []byte) ([]byte, error) {
	d, err := ParseV2(data)
	if err != nil {
		return nil, err
	}
	return d.RootV2(), nil
}

var errMalformedV2 = errors.New("oracle data v2: malformed")

// ParseV2 reads version 2 serialized oracle data and checks every rule of the format: the depth,
// the element counts, the dictionary strictly ascending with every member used, valid keys, distinct
// keys, values valid or empty and at least one value per key, and the canonical encoding.
func ParseV2(data []byte) (*Data, error) {
	if len(data) == 0 {
		return &Data{}, nil
	}
	if data[0] != Version2 {
		return nil, fmt.Errorf("%w %d", ErrUnknownVersion, data[0])
	}
	if len(data) > MaxDataSize {
		return nil, fmt.Errorf("%w: %d bytes, over the bound", errMalformedV2, len(data))
	}
	root, err := tuples.TupleFromBytes(data[1:], maxTupleElements)
	if err != nil || root.NumElements() != 2 {
		return nil, fmt.Errorf("%w: root", errMalformedV2)
	}
	dt, err := tuples.TupleFromBytes(root.MustAt(0), maxTupleElements)
	if err != nil || dt.NumElements() == 0 {
		return nil, fmt.Errorf("%w: dictionary", errMalformedV2)
	}
	m := dt.NumElements()
	ret := &Data{Dictionary: make([]Prefix, m)}
	for i := 0; i < m; i++ {
		p := dt.MustAt(i)
		if len(p) != PrefixLen || (i > 0 && bytes.Compare(ret.Dictionary[i-1][:], p) >= 0) {
			return nil, fmt.Errorf("%w: dictionary entry %d", errMalformedV2, i)
		}
		copy(ret.Dictionary[i][:], p)
	}
	vt, err := tuples.TupleFromBytes(root.MustAt(1), maxTupleElements)
	if err != nil || vt.NumElements() == 0 {
		return nil, fmt.Errorf("%w: keys", errMalformedV2)
	}
	used := make([]bool, m)
	seen := make(map[string]bool)
	for k := 0; k < vt.NumElements(); k++ {
		kt, err := tuples.TupleFromBytes(vt.MustAt(k), maxTupleElements)
		if err != nil || kt.NumElements() != 1+m || !ValidKey(kt.MustAt(0)) || seen[string(kt.MustAt(0))] {
			return nil, fmt.Errorf("%w: key tuple %d", errMalformedV2, k)
		}
		kv := KeyValues{Key: kt.MustAt(0)}
		seen[string(kv.Key)] = true
		for i := 0; i < m; i++ {
			v := kt.MustAt(1 + i)
			if len(v) == 0 {
				continue
			}
			if !ValidValue(v) {
				return nil, fmt.Errorf("%w: value %d of key tuple %d", errMalformedV2, i, k)
			}
			kv.Entries = append(kv.Entries, Entry{Index: uint16(i), Value: v})
			used[i] = true
		}
		if len(kv.Entries) == 0 {
			return nil, fmt.Errorf("%w: key tuple %d holds no value", errMalformedV2, k)
		}
		ret.Keys = append(ret.Keys, kv)
	}
	for i, u := range used {
		if !u {
			return nil, fmt.Errorf("%w: dictionary entry %d unused", errMalformedV2, i)
		}
	}
	if !bytes.Equal(ret.BytesV2(), data) {
		return nil, fmt.Errorf("%w: not in canonical encoding", errMalformedV2)
	}
	return ret, nil
}

// ValueAtV2 reads the value of the i-th sequencer of the dictionary under the k-th key of version 2
// serialized oracle data, parsing only the tuples on the way; nil when that sequencer has none. It
// trusts the structure: use it on oracle data already checked against its commitment.
func ValueAtV2(data []byte, k, i int) ([]byte, error) {
	if len(data) == 0 || data[0] != Version2 {
		return nil, ErrUnknownVersion
	}
	v, err := tuples.AtPath(data[1:], maxTupleElements, 1, k, 1+i)
	if err != nil || len(v) == 0 {
		return nil, err
	}
	return v, nil
}

// KeyProofV2 is the proof of the k-th key's values: the dictionary and the key tuple, serialized,
// and the hashes of the dictionary and of every key tuple, in order, the k-th included.
func (d *Data) KeyProofV2(k int) (dict, key []byte, hashes [][]byte) {
	dict, keys := d.treeV2()
	hashes = make([][]byte, 0, 1+len(keys))
	hashes = append(hashes, tuples.Hash(RootSize, dict))
	for _, kt := range keys {
		hashes = append(hashes, tuples.Hash(RootSize, kt))
	}
	return dict, keys[k], hashes
}

// VerifyKeyV2 checks a proof of the k-th key's values against a root: the dictionary and the key
// tuple must hash to their places among the hashes, and the hashes to the root. The caller parses
// key and dict with the format's rules to read the values.
func VerifyKeyV2(root []byte, k int, dict, key []byte, hashes [][]byte) bool {
	if len(root) != RootSize || k < 0 || 1+k >= len(hashes) {
		return false
	}
	if !bytes.Equal(tuples.Hash(RootSize, dict), hashes[0]) || !bytes.Equal(tuples.Hash(RootSize, key), hashes[1+k]) {
		return false
	}
	cat := make([]byte, 0, RootSize*len(hashes))
	for _, h := range hashes {
		if len(h) != RootSize {
			return false
		}
		cat = append(cat, h...)
	}
	return bytes.Equal(tuples.Hash(RootSize, cat), root)
}

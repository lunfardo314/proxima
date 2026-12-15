package oracle

import (
	"bytes"
	"encoding/hex"
	"math/rand"
	"testing"

	"github.com/lunfardo314/easyfl/tuples"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/blake2b"
)

// Tests of serialization version 2: the tuple tree of fixed depth and its 24-byte root. The cut on
// version 2 is checked against the reference in determinism_test.go, with version 1.

// blake192 is the hash of the version 2 tree, computed here without the easyfl helpers, so that the
// root is checked against an independent implementation.
func blake192(b []byte) []byte {
	h, _ := blake2b.New(24, nil)
	h.Write(b)
	return h.Sum(nil)
}

// checkCanonicalV2 verifies what every reader of version 2 relies on: the bound, the version byte,
// the round trip through ParseV2, the root over the dictionary and each key tuple, every value
// readable lazily, and a proof of every key.
func checkCanonicalV2(t *testing.T, d *Data) {
	b := d.BytesV2()
	if d.IsEmpty() {
		require.Nil(t, b)
		require.Nil(t, d.RootV2())
		return
	}
	require.LessOrEqual(t, len(b), MaxDataSize)
	require.Equal(t, Version2, b[0])
	parsed, err := ParseV2(b)
	require.NoError(t, err)
	require.Equal(t, b, parsed.BytesV2())
	require.Equal(t, d.Bytes(), parsed.Bytes(), "version 2 carries the same table as version 1")

	root := d.RootV2()
	require.Len(t, root, RootSize)
	fromBlob, err := RootV2Of(b)
	require.NoError(t, err)
	require.Equal(t, root, fromBlob)

	// the root rebuilt from the blob's own tree, with an independent hash
	dict, err := tuples.AtPath(b[1:], maxTupleElements, 0)
	require.NoError(t, err)
	keys, err := tuples.TupleFromBytes(mustAt(t, b[1:], 1), maxTupleElements)
	require.NoError(t, err)
	cat := blake192(dict)
	keys.ForEach(func(_ int, kt []byte) bool {
		cat = append(cat, blake192(kt)...)
		return true
	})
	require.Equal(t, blake192(cat), root)

	for k, kv := range d.Keys {
		values := make(map[int][]byte)
		for _, e := range kv.Entries {
			values[int(e.Index)] = e.Value
		}
		for i := range d.Dictionary {
			v, err := ValueAtV2(b, k, i)
			require.NoError(t, err)
			require.Equal(t, values[i], v, "key %d sequencer %d", k, i)
		}
		pd, pk, hashes := d.KeyProofV2(k)
		require.True(t, VerifyKeyV2(root, k, pd, pk, hashes), "proof of key %d", k)
	}
}

func mustAt(t *testing.T, b []byte, path ...int) []byte {
	v, err := tuples.AtPath(b, maxTupleElements, path...)
	require.NoError(t, err)
	return v
}

// small is a table of two keys over three sequencers: "vote1" declared by all three, "BTC/USD" by
// the first and the third, so its tuple holds one empty element.
func small() *Data {
	return &Data{
		Dictionary: []Prefix{{1, 1, 1, 1, 1, 1, 1, 1}, {2, 2, 2, 2, 2, 2, 2, 2}, {3, 3, 3, 3, 3, 3, 3, 3}},
		Keys: []KeyValues{
			{Key: []byte("vote1"), Entries: []Entry{{0, []byte("y")}, {1, []byte("n")}, {2, []byte("y")}}},
			{Key: []byte("BTC/USD"), Entries: []Entry{{0, []byte{0x40, 0xf7, 0xae, 0x88, 0, 0, 0, 0}}, {2, []byte{0x40, 0xf7, 0xae, 0x90, 0, 0, 0, 0}}}},
		},
	}
}

// Fixed vectors of a small table: the serialization and the root are pinned, so that other
// implementations (the dagstore, a Rust reader) can be checked byte for byte.
func TestSerializationVectorV2(t *testing.T) {
	d := small()
	checkCanonicalV2(t, d)
	require.Equal(t,
		"0240021d40030801010101010101010802020202020202020803030303030303032f40020e400405766f7465310179016e01791d4004074254432f5553440840f7ae8800000000000840f7ae9000000000",
		hex.EncodeToString(d.BytesV2()), "serialization")
	require.Equal(t, "6638080ca1f797684e2db4037526c813cae7819143a32605", hex.EncodeToString(d.RootV2()), "root")
}

// A tree that breaks any rule of the format is refused: each case starts from the valid small table
// and changes one thing.
func TestParseV2Hostile(t *testing.T) {
	d := small()
	dict, keys := d.treeV2()
	tree := func(parts ...[]byte) []byte {
		return append([]byte{Version2}, tuples.MakeTupleFromDataElements(parts...).Bytes()...)
	}
	keyTuple := func(elems ...[]byte) []byte { return tuples.MakeTupleFromDataElements(elems...).Bytes() }
	keysOf := func(kts ...[]byte) []byte { return tuples.MakeTupleFromDataElements(kts...).Bytes() }
	p1, p2, p3 := d.Dictionary[0][:], d.Dictionary[1][:], d.Dictionary[2][:]
	y := []byte("y")

	valid := tree(dict, keysOf(keys...))
	_, err := ParseV2(valid)
	require.NoError(t, err)

	cases := map[string][]byte{
		"version 1 byte":       append([]byte{Version}, valid[1:]...),
		"unknown version":      append([]byte{9}, valid[1:]...),
		"root of one element":  tree(dict),
		"root of three":        tree(dict, keysOf(keys...), []byte{1}),
		"trailing byte":        append(slicesClone(valid), 0),
		"truncated":            valid[:len(valid)-1],
		"not a tuple":          {Version2, 0xff, 0xff, 1},
		"empty dictionary":     tree(keyTuple(), keysOf(keys...)),
		"prefix of 7 bytes":    tree(keyTuple(p1, p2, p3[:7]), keysOf(keys...)),
		"dictionary unordered": tree(keyTuple(p2, p1, p3), keysOf(keys...)),
		"dictionary repeated":  tree(keyTuple(p1, p1, p3), keysOf(keys...)),
		"no keys":              tree(dict, keysOf()),
		"key tuple too short":  tree(dict, keysOf(keyTuple([]byte("vote1"), y, y))),
		"key tuple too long":   tree(dict, keysOf(keyTuple([]byte("vote1"), y, y, y, y))),
		"key with a space":     tree(dict, keysOf(keyTuple([]byte("vote 1"), y, y, y))),
		"key of 9 bytes":       tree(dict, keysOf(keyTuple([]byte("123456789"), y, y, y))),
		"empty key":            tree(dict, keysOf(keyTuple([]byte{}, y, y, y))),
		"key repeated":         tree(dict, keysOf(keyTuple([]byte("vote1"), y, y, y), keyTuple([]byte("vote1"), y, y, y))),
		"value of 256 bytes":   tree(dict, keysOf(keyTuple([]byte("vote1"), y, bytes.Repeat(y, 256), y))),
		"key with no value":    tree(dict, keysOf(keyTuple([]byte("vote1"), y, y, y), keyTuple([]byte("vote2"), nil, nil, nil))),
		"sequencer unused":     tree(dict, keysOf(keyTuple([]byte("vote1"), y, nil, y))),
		"key tuple not tuple":  tree(dict, keysOf([]byte("vote1"))),
		"oversize":             append([]byte{Version2}, bytes.Repeat([]byte{0}, MaxDataSize)...),
	}
	for name, b := range cases {
		_, err := ParseV2(b)
		require.Error(t, err, name)
		_, err = RootV2Of(b)
		require.Error(t, err, name)
	}

	// a non-canonical encoding of the same tree: the dictionary written with 2-byte element lengths
	wide := append([]byte{0x80, 0x03}, []byte{0, 8}...)
	wide = append(wide, p1...)
	wide = append(append(wide, 0, 8), p2...)
	wide = append(append(wide, 0, 8), p3...)
	_, err = tuples.TupleFromBytes(wide)
	require.NoError(t, err, "the wide dictionary is a readable tuple")
	_, err = ParseV2(tree(wide, keysOf(keys...)))
	require.Error(t, err, "non-canonical encoding")
}

func slicesClone(b []byte) []byte { return append([]byte(nil), b...) }

// A proof of one key fails when anything in it is changed: the key tuple, the dictionary, another
// key's hash, the position, or the root.
func TestKeyProofV2Tampered(t *testing.T) {
	d := small()
	root := d.RootV2()
	dict, key, hashes := d.KeyProofV2(1)
	require.True(t, VerifyKeyV2(root, 1, dict, key, hashes))

	other := slicesClone(key)
	other[len(other)-1] ^= 1
	require.False(t, VerifyKeyV2(root, 1, dict, other, hashes), "value changed")
	otherDict := slicesClone(dict)
	otherDict[len(otherDict)-1] ^= 1
	require.False(t, VerifyKeyV2(root, 1, otherDict, key, hashes), "dictionary changed")
	h := append([][]byte(nil), hashes...)
	h[1] = bytes.Repeat([]byte{7}, RootSize)
	require.False(t, VerifyKeyV2(root, 1, dict, key, h), "other key's hash changed")
	require.False(t, VerifyKeyV2(root, 0, dict, key, hashes), "wrong position")
	require.False(t, VerifyKeyV2(root, 2, dict, key, hashes), "position out of range")
	require.False(t, VerifyKeyV2(append(slicesClone(root[:RootSize-1]), root[RootSize-1]^1), 1, dict, key, hashes), "root changed")
	require.False(t, VerifyKeyV2(root[:16], 1, dict, key, hashes), "short root")
}

// Version 2 of random tables built from hostile declarations: every table passes the canonical
// checks, and the empty table has no serialization and no root.
func TestRandomTablesV2(t *testing.T) {
	require.Nil(t, (&Data{}).BytesV2())
	require.Nil(t, (&Data{}).RootV2())
	for seed := int64(1); seed <= 20; seed++ {
		g := gen{rnd: rand.New(rand.NewSource(seed))}
		decls := g.make(scenario{seqs: 1 + g.rnd.Intn(300), keyPool: 1 + g.rnd.Intn(200), keysPerSeq: 1 + g.rnd.Intn(30),
			maxValue: 1 + g.rnd.Intn(MaxValueLen), prefixPool: g.rnd.Intn(50), dupPerSeq: g.rnd.Intn(4), junkPerSeq: g.rnd.Intn(4), pBadDecl: 0.1})
		checkCanonicalV2(t, BuildV2(decls))
	}
}

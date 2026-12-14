package oracle

import (
	"bytes"
	"encoding/hex"
	"fmt"
	"math/rand"
	"testing"

	"github.com/lunfardo314/easyfl/tuples"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

func pair(k, v string) []byte { return append(append([]byte(k), 0), v...) }

func decl(elems ...[]byte) []byte { return tuples.MakeTupleFromDataElements(elems...).Bytes() }

func chainID(b ...byte) (ret base.ChainID) {
	copy(ret[:], b)
	return
}

// The canonical rule on hostile input: unsorted, repeated keys, 0x00 inside a value, no separator,
// keys out of bounds or not printable ASCII, empty and over-long values. Only valid pairs remain,
// one per key, the greatest value, in key order.
func TestDeclaredSetHostile(t *testing.T) {
	in := decl(
		pair("vote2", "n"),
		pair("vote1", "y"),
		pair("vote1", "n"),       // smaller than "y": dropped
		pair("vote10", "a\x00b"), // 0x00 inside the value is kept
		[]byte("noseparator"),
		pair("123456789", "x"), // 9-byte key
		pair("a b", "x"),       // space
		pair("é", "x"),         // not ASCII
		pair("", "x"),          // empty key
		pair("empty", ""),      // empty value
		pair("long", string(bytes.Repeat([]byte{1}, 256))),
		pair("ok255", string(bytes.Repeat([]byte{2}, 255))),
		pair("vote2", "n"), // identical pair collapses
	)
	got := DeclaredSet(in)
	var keys []string
	for _, p := range got {
		keys = append(keys, string(p.Key))
	}
	require.Equal(t, []string{"ok255", "vote1", "vote10", "vote2"}, keys)
	require.Equal(t, "y", string(got[1].Value))
	require.Equal(t, "a\x00b", string(got[2].Value))
	require.Equal(t, 255, len(got[0].Value))
}

// Malformed, empty or too long declarations are an empty set.
func TestDeclaredSetMalformed(t *testing.T) {
	require.Empty(t, DeclaredSet(nil))
	require.Empty(t, DeclaredSet([]byte{1, 2, 3}))
	require.Empty(t, DeclaredSet(append(decl(pair("a", "b")), 0))) // trailing byte
	many := make([][]byte, MaxDeclarationElements+1)
	for i := range many {
		many[i] = pair(fmt.Sprintf("k%d", i), "v")
	}
	require.Empty(t, DeclaredSet(decl(many...)))
	require.Len(t, DeclaredSet(decl(many[:MaxDeclarationElements]...)), MaxDeclarationElements)
}

// A declaration a builder writes reads back as the same set, and an honest one is unchanged.
func TestEncodeDeclaration(t *testing.T) {
	enc := EncodeDeclaration([]Pair{{[]byte("vote2"), []byte("n")}, {[]byte("vote1"), []byte("y")}, {[]byte("bad key"), []byte("x")}})
	set := DeclaredSet(enc)
	require.Len(t, set, 2)
	require.Equal(t, enc, EncodeDeclaration(set))
	require.Nil(t, EncodeDeclaration(nil))
}

// Keys rank by declaring capital, then own capital, then key bytes; the dictionary is ordered by full
// chain ID and the entries by index.
func TestBuildRanking(t *testing.T) {
	ps := func(kv ...string) (ret []Pair) {
		for i := 0; i < len(kv); i += 2 {
			ret = append(ret, Pair{[]byte(kv[i]), []byte(kv[i+1])})
		}
		return
	}
	d := Build([]Declaration{
		{SequencerID: chainID(3), Pairs: ps("b", "3", "c", "3"), Capital: 10, OwnCapital: 5},
		{SequencerID: chainID(1), Pairs: ps("a", "1", "c", "1"), Capital: 10, OwnCapital: 1},
		{SequencerID: chainID(2), Pairs: ps("a", "2", "b", "2"), Capital: 10, OwnCapital: 5},
		{SequencerID: chainID(4), Pairs: ps("d", "4"), Capital: 10, OwnCapital: 5},
		{SequencerID: chainID(5)}, // declares nothing, not in the dictionary
	})
	// a, b, c have 20 capital; own: a 6, b 10, c 6 -> b, then a and c tied, by key bytes; d has 10
	var keys []string
	for _, kv := range d.Keys {
		keys = append(keys, string(kv.Key))
	}
	require.Equal(t, []string{"b", "a", "c", "d"}, keys)
	require.Equal(t, []Prefix{PrefixOf(chainID(1)), PrefixOf(chainID(2)), PrefixOf(chainID(3)), PrefixOf(chainID(4))}, d.Dictionary)
	require.Equal(t, []Entry{{1, []byte("2")}, {2, []byte("3")}}, d.Keys[0].Entries)

	back, err := Parse(d.Bytes())
	require.NoError(t, err)
	require.Equal(t, d, back)
	require.Equal(t, Version, d.Bytes()[0])
	require.Len(t, d.Commitment(), CommitmentSize)
}

// Two sequencers sharing a prefix: only the greater full chain ID is kept, as with repeated keys.
func TestBuildPrefixCollision(t *testing.T) {
	lo, hi := chainID(7, 7, 7, 7, 7, 7, 7, 7, 1), chainID(7, 7, 7, 7, 7, 7, 7, 7, 2)
	d := Build([]Declaration{
		{SequencerID: hi, Pairs: []Pair{{[]byte("v"), []byte("hi")}}, Capital: 1},
		{SequencerID: lo, Pairs: []Pair{{[]byte("v"), []byte("lo")}, {[]byte("w"), []byte("lo")}}, Capital: 100},
	})
	require.Len(t, d.Dictionary, 1)
	require.Len(t, d.Keys, 1)
	require.Equal(t, "hi", string(d.Keys[0].Entries[0].Value))
}

// Empty input is empty oracle data, with no bytes and no commitment.
func TestBuildEmpty(t *testing.T) {
	d := Build([]Declaration{{SequencerID: chainID(1)}})
	require.True(t, d.IsEmpty())
	require.Nil(t, d.Bytes())
	require.Nil(t, d.Commitment())
}

// The cut: many sequencers declaring many keys are cut to at most MaxDataSize bytes, the size computed
// during the cut matches the serialization, and adding one more key would not have fit.
func TestBuildCut(t *testing.T) {
	rnd := rand.New(rand.NewSource(1))
	var decls []Declaration
	for s := 0; s < 120; s++ {
		var pairs []Pair
		for k := 0; k < 40; k++ {
			v := make([]byte, 1+rnd.Intn(MaxValueLen))
			rnd.Read(v)
			pairs = append(pairs, Pair{[]byte(fmt.Sprintf("k%03d", rnd.Intn(300))), v})
		}
		pairs = DeclaredSet(EncodeDeclaration(pairs))
		decls = append(decls, Declaration{SequencerID: chainID(byte(s), byte(s>>8), 1), Pairs: pairs, Capital: uint64(rnd.Intn(1000)), OwnCapital: uint64(rnd.Intn(100))})
	}
	d := Build(decls)
	require.False(t, d.IsEmpty())
	require.LessOrEqual(t, len(d.Bytes()), MaxDataSize)
	// one key may carry up to 120 entries of 258 bytes, so the cut may stop that far below the bound
	require.Greater(t, len(d.Bytes()), MaxDataSize-120*258)
	back, err := Parse(d.Bytes())
	require.NoError(t, err)
	require.Equal(t, d.Bytes(), back.Bytes())
}

// The exact size the cut computes equals the serialized length, at and around the bound.
func TestBuildSizeExact(t *testing.T) {
	for n := 1; n < 200; n += 7 {
		var decls []Declaration
		for s := 0; s < n; s++ {
			decls = append(decls, Declaration{SequencerID: chainID(byte(s), 9), Pairs: []Pair{{[]byte("k"), bytes.Repeat([]byte{byte(s)}, 1+s%MaxValueLen)}}, Capital: 1})
		}
		d := Build(decls)
		if d.IsEmpty() {
			// the top key alone exceeds the bound
			require.Greater(t, tupleSize(2, 0, 0)+dictionarySize(n)+keyTupleSizeOf(decls), MaxDataSize-100)
			continue
		}
		require.Len(t, d.Keys[0].Entries, n)
		require.Equal(t, len(d.Bytes()), 1+tupleSize(2, max(dictionarySize(n), keyTupleSizeOf(decls)), dictionarySize(n)+keyTupleSizeOf(decls)))
	}
}

func keyTupleSizeOf(decls []Declaration) int {
	m := make(map[int][]byte)
	for i, d := range decls {
		m[i] = d.Pairs[0].Value
	}
	return keyTupleSize("k", m)
}

// A top-ranked key larger than the bound empties the oracle data; the cut never skips it.
func TestBuildTopKeyTooLarge(t *testing.T) {
	var decls []Declaration
	for s := 0; s < 140; s++ {
		decls = append(decls, Declaration{SequencerID: chainID(byte(s), 3), Pairs: []Pair{{[]byte("big"), bytes.Repeat([]byte{1}, MaxValueLen)}, {[]byte("small"), []byte("x")}}, Capital: 10})
	}
	decls = append(decls, Declaration{SequencerID: chainID(0xff), Pairs: []Pair{{[]byte("big"), []byte("x")}}, Capital: 10})
	require.True(t, Build(decls).IsEmpty())
}

// Parse refuses an unknown version as unreadable, and malformed bytes.
func TestParseErrors(t *testing.T) {
	_, err := Parse([]byte{2, 0, 0})
	require.ErrorIs(t, err, ErrUnknownVersion)
	_, err = Parse([]byte{Version, 1})
	require.Error(t, err)
	d, err := Parse(nil)
	require.NoError(t, err)
	require.True(t, d.IsEmpty())
}

// A fixed vector, so other implementations (the dagstore, a Rust reader) can be checked against it.
func TestSerializationVector(t *testing.T) {
	d := Build([]Declaration{
		{SequencerID: chainID(0xaa, 1), Pairs: []Pair{{[]byte("vote1"), []byte("y")}}, Capital: 5, OwnCapital: 5},
		{SequencerID: chainID(0x0b, 2), Pairs: []Pair{{[]byte("vote1"), []byte("n")}, {[]byte("vote2"), []byte("y")}}, Capital: 3, OwnCapital: 3},
	})
	got := hex.EncodeToString(d.Bytes())
	require.Equal(t, expectedVector, got)
	require.Equal(t, "851523fb8ea58951add04117ddd8d6dbfe3c7445842d6896bd4f53e39f34070f", hex.EncodeToString(d.Commitment()))
}

// expectedVector is the serialization of TestSerializationVector, checked by hand against the format:
//
//	01                                    version
//	4003                                  tuple of 3 elements, 1-byte lengths
//	14 4002 08 0b02000000000000 08 aa01..  dictionary: two prefixes, ascending by full chain ID
//	10 4003 05 vote1 03 0000 6e 03 0001 79 vote1 (capital 8): "n" from index 0, "y" from index 1
//	0c 4002 05 vote2 03 0000 79            vote2 (capital 3): "y" from index 0
const expectedVector = "014003144002080b0200000000000008aa0100000000000010400305766f7465310300006e030001790c400205766f74653203000079"

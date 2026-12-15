package oracle

import (
	"bytes"
	"cmp"
	"math"
	"math/rand"
	"slices"
	"testing"

	"github.com/lunfardo314/easyfl/tuples"
	"github.com/lunfardo314/proxima/ledger/base"
	"github.com/stretchr/testify/require"
)

// Determinism tests of the oracle data: every node must derive byte-identical oracle data, hence the
// same commitment, from the same delta. Build is checked against refBuild, an independent and naive
// implementation of the rule in kb/oracle_data.md that cuts by serializing every candidate table,
// and against permutations of its input, repeated runs (Go randomizes map iteration on every run)
// and the canonical properties of the result. Inputs come from raw declaration bytes, malformed ones
// included, through DeclaredSet, as on a node.

// refBuild is the rule written out directly: one sequencer per prefix (the greatest chain ID), keys
// ranked by declaring capital, own capital and key bytes, and the longest leading part of the ranking
// whose serialization is at most MaxDataSize.
func refBuild(decls []Declaration, f format) *Data {
	return refBuildBound(decls, MaxDataSize, f)
}

// format is one serialization: how Build cuts for it and how a table serializes in it.
type format struct {
	name  string
	build func([]Declaration) *Data
	bytes func(*Data) []byte
}

// formats are the serializations every determinism test runs on: version 1, produced by nodes, and
// version 2, built and not yet produced.
var formats = []format{{"v1", Build, (*Data).Bytes}, {"v2", BuildV2, (*Data).BytesV2}}

// refBuildBound is refBuild with another size bound; math.MaxInt gives the uncut table.
func refBuildBound(decls []Declaration, bound int, f format) *Data {
	byPrefix := make(map[Prefix]Declaration)
	for _, d := range decls {
		if len(d.Pairs) == 0 {
			continue
		}
		p := PrefixOf(d.SequencerID)
		if cur, ok := byPrefix[p]; !ok || bytes.Compare(d.SequencerID[:], cur.SequencerID[:]) > 0 {
			byPrefix[p] = d
		}
	}
	type rankedKey struct {
		key            string
		capital, owned uint64
		values         map[base.ChainID][]byte
	}
	keys := make(map[string]*rankedKey)
	for _, d := range byPrefix {
		for _, p := range d.Pairs {
			k := keys[string(p.Key)]
			if k == nil {
				k = &rankedKey{key: string(p.Key), values: make(map[base.ChainID][]byte)}
				keys[k.key] = k
			}
			k.capital = satAdd(k.capital, d.Capital)
			k.owned = satAdd(k.owned, d.OwnCapital)
			k.values[d.SequencerID] = p.Value
		}
	}
	var ranking []*rankedKey
	for _, k := range keys {
		ranking = append(ranking, k)
	}
	slices.SortFunc(ranking, func(a, b *rankedKey) int {
		switch {
		case a.capital != b.capital:
			return -cmp.Compare(a.capital, b.capital)
		case a.owned != b.owned:
			return -cmp.Compare(a.owned, b.owned)
		}
		return cmp.Compare(a.key, b.key)
	})
	table := func(kept []*rankedKey) *Data {
		var ids []base.ChainID
		seen := make(map[base.ChainID]bool)
		for _, k := range kept {
			for id := range k.values {
				if !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
		}
		slices.SortFunc(ids, func(a, b base.ChainID) int { return bytes.Compare(a[:], b[:]) })
		ret := &Data{}
		for _, id := range ids {
			ret.Dictionary = append(ret.Dictionary, PrefixOf(id))
		}
		for _, k := range kept {
			kv := KeyValues{Key: []byte(k.key)}
			for i, id := range ids {
				if v, ok := k.values[id]; ok {
					kv.Entries = append(kv.Entries, Entry{Index: uint16(i), Value: v})
				}
			}
			ret.Keys = append(ret.Keys, kv)
		}
		return ret
	}
	var kept []*rankedKey
	for _, k := range ranking {
		if len(f.bytes(table(append(slices.Clone(kept), k)))) > bound {
			break
		}
		kept = append(kept, k)
	}
	return table(kept)
}

func satAdd(a, b uint64) uint64 {
	if a > math.MaxUint64-b {
		return math.MaxUint64
	}
	return a + b
}

// gen produces raw declarations and capital for one test scenario.
type gen struct {
	rnd *rand.Rand
}

const printable = "!\"#$%&'()*+,-./0123456789:;<=>?@ABCDEFGHIJKLMNOPQRSTUVWXYZ[\\]^_`abcdefghijklmnopqrstuvwxyz{|}~"

func (g gen) key() string {
	b := make([]byte, 1+g.rnd.Intn(MaxKeyLen))
	for i := range b {
		b[i] = printable[g.rnd.Intn(len(printable))]
	}
	return string(b)
}

func (g gen) value(maxLen int) []byte {
	v := make([]byte, 1+g.rnd.Intn(maxLen))
	g.rnd.Read(v)
	return v
}

// keys returns n distinct valid keys
func (g gen) keys(n int) []string {
	seen := make(map[string]bool)
	var ret []string
	for len(ret) < n {
		if k := g.key(); !seen[k] {
			seen[k] = true
			ret = append(ret, k)
		}
	}
	return ret
}

// junk is one malformed or out-of-bounds element of a declaration
func (g gen) junk() []byte {
	switch g.rnd.Intn(9) {
	case 0:
		return []byte("noseparator")
	case 1:
		return append([]byte("123456789"), 0, 'x') // key too long
	case 2:
		return []byte{0, 'x'} // empty key
	case 3:
		return append([]byte("k"), 0) // empty value
	case 4:
		return append(append([]byte("k"), 0), bytes.Repeat([]byte{7}, MaxValueLen+1)...)
	case 5:
		return append([]byte("a b"), 0, 'x') // space
	case 6:
		return append([]byte{'k', 0x80}, 0, 'x') // not ASCII
	case 7:
		return append([]byte{'k', 0x1F}, 0, 'x') // control character
	default:
		return nil // empty element
	}
}

// declaration encodes elements as a declaration; malformed bytes are produced with probability pBad
func (g gen) declaration(elems [][]byte, pBad float64) []byte {
	g.rnd.Shuffle(len(elems), func(i, j int) { elems[i], elems[j] = elems[j], elems[i] })
	b := tuples.MakeTupleFromDataElements(elems...).Bytes()
	if g.rnd.Float64() >= pBad {
		return b
	}
	switch g.rnd.Intn(4) {
	case 0:
		return b[:g.rnd.Intn(len(b))] // truncated
	case 1:
		return append(b, 0) // trailing byte
	case 2:
		r := make([]byte, 1+g.rnd.Intn(64))
		g.rnd.Read(r)
		return r // random bytes
	default:
		many := make([][]byte, MaxDeclarationElements+1)
		for i := range many {
			many[i] = pair("k", "v")
		}
		return tuples.MakeTupleFromDataElements(many...).Bytes() // over the parse limit
	}
}

func (g gen) capital() uint64 {
	switch g.rnd.Intn(6) {
	case 0:
		return 0
	case 1:
		return math.MaxUint64 - uint64(g.rnd.Intn(3)) // saturating sums
	case 2:
		return 1_000_000 * uint64(1+g.rnd.Intn(3)) // frequent ties
	default:
		return g.rnd.Uint64() >> uint(g.rnd.Intn(40))
	}
}

// scenario describes the declarations of one branch's delta
type scenario struct {
	name          string
	seqs          int     // sequencers in the delta
	keyPool       int     // distinct keys they draw from
	keysPerSeq    int     // keys each declares at most
	maxValue      int     // longest value
	prefixPool    int     // if > 0, sequencers share this many 8-byte prefixes
	dupPerSeq     int     // repeated keys per declaration, with other values
	junkPerSeq    int     // malformed or out-of-bounds elements per declaration
	pBadDecl      float64 // share of declarations that do not parse at all
	expectCut     bool    // the 32 KiB bound must cut the ranking
	expectNoCut   bool    // the whole ranking must fit
	expectEmpty   bool    // the top key alone exceeds the bound
	expectNonZero bool    // the oracle data must not be empty
	v1Only        bool    // the cut expectations hold for version 1 only, version 2 being more compact
}

// make builds the raw declarations and turns them into Build's input as a node does
func (g gen) make(sc scenario) []Declaration {
	pool := g.keys(sc.keyPool)
	var prefixes [][]byte
	for i := 0; i < sc.prefixPool; i++ {
		p := make([]byte, PrefixLen)
		g.rnd.Read(p)
		prefixes = append(prefixes, p)
	}
	decls := make([]Declaration, 0, sc.seqs)
	for i := 0; i < sc.seqs; i++ {
		var id base.ChainID
		g.rnd.Read(id[:])
		if len(prefixes) > 0 {
			copy(id[:], prefixes[g.rnd.Intn(len(prefixes))])
		}
		var elems [][]byte
		n := 1 + g.rnd.Intn(sc.keysPerSeq)
		for _, ki := range g.rnd.Perm(len(pool))[:min(n, len(pool))] {
			elems = append(elems, append(append([]byte(pool[ki]), 0), g.value(sc.maxValue)...))
		}
		for j := 0; j < sc.dupPerSeq && len(elems) > 0; j++ {
			k := elems[g.rnd.Intn(len(elems))]
			k = k[:bytes.IndexByte(k, 0)]
			elems = append(elems, append(append(slices.Clone(k), 0), g.value(sc.maxValue)...))
		}
		for j := 0; j < sc.junkPerSeq; j++ {
			elems = append(elems, g.junk())
		}
		own := g.capital()
		decls = append(decls, Declaration{
			SequencerID: id,
			Pairs:       DeclaredSet(g.declaration(elems, sc.pBadDecl)),
			Capital:     satAdd(own, g.capital()),
			OwnCapital:  own,
		})
	}
	return decls
}

// checkCanonical verifies the properties every node relies on: the bound, the round trip through
// Parse, the dictionary ordered by prefix with no prefix twice and every member used, entries
// ascending by index, keys unique and valid, values within bounds.
func checkCanonical(t *testing.T, d *Data) {
	b := d.Bytes()
	if d.IsEmpty() {
		require.Nil(t, b)
		require.Nil(t, d.Commitment())
		return
	}
	require.LessOrEqual(t, len(b), MaxDataSize)
	require.Equal(t, Version, b[0])
	parsed, err := Parse(b)
	require.NoError(t, err)
	require.Equal(t, b, parsed.Bytes())
	require.Equal(t, d.Commitment(), Commitment(b))
	require.Len(t, d.Commitment(), CommitmentSize)

	used := make([]bool, len(d.Dictionary))
	keys := make(map[string]bool)
	for _, kv := range d.Keys {
		require.True(t, ValidKey(kv.Key), "key %q", kv.Key)
		require.False(t, keys[string(kv.Key)], "key %q twice", kv.Key)
		keys[string(kv.Key)] = true
		require.NotEmpty(t, kv.Entries)
		for i, e := range kv.Entries {
			require.Less(t, int(e.Index), len(d.Dictionary))
			require.True(t, ValidValue(e.Value))
			if i > 0 {
				require.Less(t, kv.Entries[i-1].Index, e.Index)
			}
			used[e.Index] = true
		}
	}
	seen := make(map[Prefix]bool)
	for i, p := range d.Dictionary {
		require.False(t, seen[p], "prefix %x twice", p)
		seen[p] = true
		require.True(t, used[i], "dictionary member %d unused", i)
	}
}

func keysOf(d *Data) []string {
	ret := []string{}
	for _, kv := range d.Keys {
		ret = append(ret, string(kv.Key))
	}
	return ret
}

func TestDeterminism(t *testing.T) {
	scenarios := []scenario{
		{name: "many keys, cut", seqs: 60, keyPool: 2000, keysPerSeq: 120, maxValue: 64, expectCut: true},
		{name: "many keys, long values, cut", seqs: 40, keyPool: 400, keysPerSeq: 40, maxValue: MaxValueLen, expectCut: true},
		{name: "many keys, no cut", seqs: 20, keyPool: 300, keysPerSeq: 30, maxValue: 4, expectNoCut: true},
		{name: "one key, many sequencers, no cut", seqs: 1500, keyPool: 1, keysPerSeq: 1, maxValue: 8, expectNoCut: true},
		{name: "two keys, many sequencers, cut", seqs: 2400, keyPool: 2, keysPerSeq: 2, maxValue: 1, expectCut: true, expectNonZero: true, v1Only: true},
		{name: "two keys, many sequencers, no cut", seqs: 1000, keyPool: 2, keysPerSeq: 2, maxValue: 2, expectNoCut: true},
		{name: "one key, too many sequencers: empty", seqs: 5000, keyPool: 1, keysPerSeq: 1, maxValue: 1, expectEmpty: true},
		{name: "one key, long values", seqs: 200, keyPool: 1, keysPerSeq: 1, maxValue: MaxValueLen},
		{name: "duplicate keys and junk", seqs: 80, keyPool: 50, keysPerSeq: 20, maxValue: 16, dupPerSeq: 10, junkPerSeq: 10, expectNoCut: true},
		{name: "malformed declarations", seqs: 100, keyPool: 30, keysPerSeq: 10, maxValue: 8, junkPerSeq: 3, pBadDecl: 0.4, expectNoCut: true},
		{name: "prefix collisions", seqs: 300, keyPool: 20, keysPerSeq: 10, maxValue: 8, prefixPool: 25, dupPerSeq: 2, expectNoCut: true},
		{name: "prefix collisions, many keys, cut", seqs: 400, keyPool: 1000, keysPerSeq: 60, maxValue: 32, prefixPool: 50, expectCut: true},
		{name: "everything at once", seqs: 500, keyPool: 800, keysPerSeq: 50, maxValue: 100, prefixPool: 200, dupPerSeq: 5, junkPerSeq: 5, pBadDecl: 0.1, expectCut: true},
	}
	for _, f := range formats {
		for _, sc := range scenarios {
			t.Run(f.name+"/"+sc.name, func(t *testing.T) {
				for seed := int64(1); seed <= 4; seed++ {
					g := gen{rnd: rand.New(rand.NewSource(seed))}
					decls := g.make(sc)

					want := refBuild(decls, f)
					got := f.build(decls)
					require.Equal(t, f.bytes(want), f.bytes(got), "seed %d: Build differs from the reference", seed)
					if f.name == "v1" {
						checkCanonical(t, got)
					} else {
						checkCanonicalV2(t, got)
					}

					// the same delta in other orders, and again under other map iteration orders
					for run := 0; run < 6; run++ {
						shuffled := slices.Clone(decls)
						g.rnd.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
						for i := range shuffled {
							shuffled[i].Pairs = slices.Clone(shuffled[i].Pairs)
							g.rnd.Shuffle(len(shuffled[i].Pairs), func(a, b int) {
								shuffled[i].Pairs[a], shuffled[i].Pairs[b] = shuffled[i].Pairs[b], shuffled[i].Pairs[a]
							})
						}
						require.Equal(t, f.bytes(got), f.bytes(f.build(shuffled)), "seed %d run %d: order changed the result", seed, run)
					}

					full := refBuildUnbounded(decls)
					switch {
					case sc.v1Only && f.name != "v1":
					case sc.expectCut:
						require.Less(t, len(got.Keys), len(full.Keys), "seed %d: expected the bound to cut", seed)
					case sc.expectNoCut:
						require.Equal(t, len(full.Keys), len(got.Keys), "seed %d: expected no cut", seed)
					}
					if sc.expectEmpty {
						require.True(t, got.IsEmpty(), "seed %d: expected empty oracle data", seed)
						require.NotEmpty(t, full.Keys)
					}
					if sc.expectNonZero {
						require.False(t, got.IsEmpty(), "seed %d", seed)
					}
					// the kept keys are the leading part of the full ranking
					require.Equal(t, slices.Clip(keysOf(full)[:len(got.Keys)]), slices.Clip(keysOf(got)), "seed %d: the cut is not a leading part", seed)
					t.Logf("seed %d: %d sequencers in, %d in the table, %d of %d keys kept, %d bytes",
						seed, len(decls), len(got.Dictionary), len(got.Keys), len(full.Keys), len(f.bytes(got)))
				}
			})
		}
	}
}

// refBuildUnbounded is the reference table with no size bound: the full ranking, uncut.
func refBuildUnbounded(decls []Declaration) *Data {
	// the reference cut never triggers when every candidate fits; serialize nothing, rank only
	byPrefix := make(map[Prefix]Declaration)
	for _, d := range decls {
		if len(d.Pairs) == 0 {
			continue
		}
		p := PrefixOf(d.SequencerID)
		if cur, ok := byPrefix[p]; !ok || bytes.Compare(d.SequencerID[:], cur.SequencerID[:]) > 0 {
			byPrefix[p] = d
		}
	}
	type rk struct {
		key            string
		capital, owned uint64
	}
	m := make(map[string]*rk)
	for _, d := range byPrefix {
		for _, p := range d.Pairs {
			r := m[string(p.Key)]
			if r == nil {
				r = &rk{key: string(p.Key)}
				m[r.key] = r
			}
			r.capital = satAdd(r.capital, d.Capital)
			r.owned = satAdd(r.owned, d.OwnCapital)
		}
	}
	var rs []*rk
	for _, r := range m {
		rs = append(rs, r)
	}
	slices.SortFunc(rs, func(a, b *rk) int {
		switch {
		case a.capital != b.capital:
			return -cmp.Compare(a.capital, b.capital)
		case a.owned != b.owned:
			return -cmp.Compare(a.owned, b.owned)
		}
		return cmp.Compare(a.key, b.key)
	})
	ret := &Data{}
	for _, r := range rs {
		ret.Keys = append(ret.Keys, KeyValues{Key: []byte(r.key)})
	}
	return ret
}

// The canonical rule does not depend on the order of a declaration's elements, and a builder's
// encoding of a declared set reads back as the same set.
func TestDeclaredSetDeterminism(t *testing.T) {
	g := gen{rnd: rand.New(rand.NewSource(7))}
	pool := g.keys(40)
	for round := 0; round < 500; round++ {
		var elems [][]byte
		for i := 0; i < 1+g.rnd.Intn(MaxDeclarationElements-1); i++ {
			switch g.rnd.Intn(5) {
			case 0:
				elems = append(elems, g.junk())
			case 1:
				if len(elems) > 0 { // an exact duplicate
					elems = append(elems, slices.Clone(elems[g.rnd.Intn(len(elems))]))
					continue
				}
				fallthrough
			default:
				elems = append(elems, append(append([]byte(pool[g.rnd.Intn(len(pool))]), 0), g.value(1+g.rnd.Intn(MaxValueLen))...))
			}
		}
		if len(elems) > MaxDeclarationElements {
			elems = elems[:MaxDeclarationElements]
		}
		set := DeclaredSet(tuples.MakeTupleFromDataElements(elems...).Bytes())
		for run := 0; run < 4; run++ {
			g.rnd.Shuffle(len(elems), func(i, j int) { elems[i], elems[j] = elems[j], elems[i] })
			require.Equal(t, set, DeclaredSet(tuples.MakeTupleFromDataElements(elems...).Bytes()), "round %d", round)
		}
		if len(set) == 0 { // an empty set encodes as no declaration
			require.Nil(t, EncodeDeclaration(set))
		} else {
			require.Equal(t, set, DeclaredSet(EncodeDeclaration(set)), "round %d", round)
		}
		// one pair per key, ascending, each the greatest of its key
		greatest := make(map[string][]byte)
		for _, el := range elems {
			i := bytes.IndexByte(el, 0)
			if i < 0 || !ValidKey(el[:i]) || !ValidValue(el[i+1:]) {
				continue
			}
			if cur, ok := greatest[string(el[:i])]; !ok || bytes.Compare(el[i+1:], cur) > 0 {
				greatest[string(el[:i])] = el[i+1:]
			}
		}
		require.Len(t, set, len(greatest), "round %d", round)
		for i, p := range set {
			require.Equal(t, greatest[string(p.Key)], p.Value, "round %d key %q", round, p.Key)
			if i > 0 {
				require.Negative(t, bytes.Compare(set[i-1].Key, p.Key))
			}
		}
	}
}

// The cut at the exact bound: value lengths are swept so that the serialized size of a candidate
// table steps byte by byte across MaxDataSize. With one key the oracle data either holds it or is
// empty; with two keys the second is kept or cut. Build must agree with the reference at every
// size, and both MaxDataSize and MaxDataSize+1 must occur.
func TestBuildAtBound(t *testing.T) {
	for _, f := range formats {
		for _, numKeys := range []int{1, 2} {
			hits := make(map[int]int)
			for n := 110; n <= 135; n++ {
				for last := 1; last <= MaxValueLen; last++ {
					decls := make([]Declaration, n)
					for i := range decls {
						decls[i].SequencerID = chainID(byte(i>>8), byte(i), 0xEE)
						decls[i].Capital, decls[i].OwnCapital = uint64(1000+i), uint64(i)
						v := bytes.Repeat([]byte{byte(i)}, MaxValueLen)
						if i == n-1 {
							v = v[:last]
						}
						if numKeys == 1 || i < n/2 {
							decls[i].Pairs = []Pair{{Key: []byte("a"), Value: v}}
						}
						if numKeys == 2 && i >= n/2 {
							// the second key, declared by sequencers with less capital in all, ranks second
							decls[i].Capital = uint64(i)
							decls[i].Pairs = []Pair{{Key: []byte("b"), Value: v}}
						}
					}
					uncut := len(f.bytes(refBuildBound(decls, math.MaxInt, f)))
					hits[uncut]++
					want, got := refBuild(decls, f), f.build(decls)
					require.Equal(t, f.bytes(want), f.bytes(got), "%s, %d keys, %d sequencers, last value %d bytes, uncut %d bytes", f.name, numKeys, n, last, uncut)
					require.Equal(t, uncut <= MaxDataSize, len(got.Keys) == numKeys, "%s, %d keys, uncut %d bytes", f.name, numKeys, uncut)
				}
			}
			require.Positive(t, hits[MaxDataSize], "%s, %d keys: no table of exactly MaxDataSize bytes", f.name, numKeys)
			require.Positive(t, hits[MaxDataSize+1], "%s, %d keys: no table of MaxDataSize+1 bytes", f.name, numKeys)
		}
	}
}

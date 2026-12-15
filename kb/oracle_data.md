# Oracle data

> **SPEC, released in v1.9.4 (2026-12-14) with serialization version 1; commitment enforced from slot 542000 (Monday 2026-12-21 12:13:38 UTC). Version 2 (section 4.1, a tuple tree with a 24-byte root) is built and tested but not produced; a later release sets the slot that switches to it. Spec of 2026-12-06.** A node release with no library upgrade, no EasyFL symbol, no change of any output's layout. Sequencers declare key/value pairs in their sequencer outputs; for every branch, each node derives from the branch's delta a deterministic table key → (sequencer ID → value), the **oracle data** of the branch; the branch may commit to its hash on its stem, and from the enforcement slot a node refuses a branch whose commitment does not match, as it refuses a wrong `NumSeq` (before it the mismatch is logged); a branch without the commitment leaves its oracle data uncommitted. Nodes keep the serialized table beside the branch in the txstore, and push it to the dagstore. This is basic infrastructure: its first and, for now, only use is sequencer voting; price feeds and other oracles come when needed. Ships in the release after v1.9.0; declarations, the commitment and storage apply as each node upgrades, and only the rejection waits for the enforcement slot (section 9). Open questions in section 11. Read before touching the sequencer output's extension tuple, the stem's `DAGDeltaData` tuple, `enforceStemValues` or the txstore key space.

## Summary

- **Declaration.** A sequencer output may carry a collection of key/value pairs in element 4 of its extension tuple (`SeqExtensionFixedIndex`, 6). The ledger does not read it. Any key of 1 to 8 printable ASCII characters may be declared, with a value of 1 to 255 bytes; there is no list of allowed keys. Each node reduces the collection to the **declared set** by one deterministic rule: pairs outside those bounds are dropped, and of pairs sharing a key the greatest remains. The declaration is paid for by the sequencer output's storage deposit, which grows with its size.
- **Per branch.** For a branch `B`, the non-branch sequencer transactions of `B`'s delta are grouped by sequencer ID. Each sequencer's **declaration** is the declared set of its latest transaction there that declares anything, taken as a whole. Regrouped by key, this gives key → (sequencer ID → value). The keys are ranked by the capital that declared them, and the ranked list is cut where its serialization would exceed a fixed bound `C` (32 KiB): the result is the **oracle data** of `B`, bounded and deterministic. A sequencer declares once per slot; one that does not declare in a slot has no values in the next branch.
- **Commitment.** The stem of `B` may carry, as element 5 of its `DAGDeltaData` tuple, the blake2b-256 hash of the serialized oracle data, or an empty element when there is none. When element 5 is present, nodes recompute it in `enforceStemValues`; from the enforcement slot a mismatch rejects the branch, before it the mismatch is logged. When it is absent, the branch commits to nothing and its oracle data is uncommitted.
- **Storage.** After `B` is attached, the node writes the serialized oracle data to the txstore under the key `txid(B) || 0x4F`, deleted with its slot, and pushes it to its dagstores. Anyone holding `B` can check a copy against the commitment without recomputing it.
- **Committed, not stored.** The ledger state holds only the commitment; the oracle data lives outside it, and its availability is not the ledger's concern.
- **What it is not.** Oracle data feeds no consensus value: not coverage, the score, eligibility, the lottery, health or the latest reliable branch. A sequencer may declare anything; the values are its own claims, and the protocol only fixes, for every branch, which claims were made.

## Purpose

**Turn feeds from the outside world into data the ledger commits to.** Data about the outside world, such as a price, an opinion or an event, is not deterministic: two observers may see different values at different times. Oracle data turns such feeds into deterministic data. Every node derives the same table for a branch, the branch commits to its hash on its stem, and the stem output is part of the branch's ledger state. The commitment sits on the stem output, so it is part of the ledger state, and inclusion is provable from the state alone, without the branch transaction: a Merkle proof of the stem output against the branch's state root (as `kb/library_proof.md` does for the upgrade output), then the hash of the table against the commitment.

**The ledger commits; it does not keep.** The ledger state commits to the oracle data of every branch through the hash on its stem, but the oracle data itself lives outside the ledger state: in the nodes' txstores, best effort, and in the dagstore. Its availability is not a concern of the ledger. A node may lack the oracle data of a branch, and the ledger neither stores them nor guarantees that anyone does; what it guarantees is that a copy found anywhere can be checked against the commitment.

**Sequencers are the natural feeds.** Every sequencer has something at risk: its capital, its chain and its income from sequencing. Its claims are subjective, and the protocol does not pretend otherwise. What it fixes is which claims were made: the table records who claimed what in every slot, and each sequencer's capital can be read from the DAG beside it (for example the coverage of its latest milestone, or the lottery capital of upgrade 9). The table carries no weights of its own, so it chooses no weighting for its readers. On that basis claims can be weighed by capital, and sequencers can be rewarded for useful feeds and penalised for forged ones, off-chain or on L2.

**Not a matter for L1 covenants.** No UTXO covenant reads oracle data, and nothing in the ledger enforces its quality. Deterministic, provable data on the ledger is what opens the use cases, off-chain and on L2.

**Open to any design.** How oracle data is used, and how claims are combined, weighed, rewarded or penalised, is left entirely to whoever uses it: this spec provides the deterministic, committed data and nothing more. The examples below show the kind of uses in view; none of them is part of the protocol.

- **Signalling on protocol upgrades (the use envisaged first).** Sequencers declare whether a proposed upgrade is acceptable to their operator, under keys such as `vote1`. Proxima is in effect owned by the majority of its tokens, and sequencers act for the capital behind them, so whoever proposes a protocol update can read the support behind it, slot by slot, and take it into account, for instance weighed by capital.
- **Price feeds for DeFi.** An L2 rollup uses oracle data as a price oracle, in the style of Chainlink. Each sequencer declares the price it observes, for example of PROX/BTC; the rollup reads the committed, now deterministic prices and derives its own value from them, for instance an average over slots and sequencers, a capital-weighted median, or anything else, and may reward or penalise each sequencer by the quality of its data.
- **Other feeds and events**, under any key: no permission and no protocol change is needed to start a new feed.

## Terms

| Term | Meaning |
|---|---|
| oracle key | Any string of 1 to 8 printable ASCII characters, 0x21 to 0x7E (section 2.1). |
| pair | One key/value pair as written in a sequencer output: the bytes `key \|\| 0x00 \|\| value`. |
| declared set | The pairs of one sequencer output after the canonical rule (section 2.2): at most one pair per key, in canonical order. |
| declaration | Per sequencer ID and branch: the declared set of that sequencer's latest declaring transaction in the branch's delta (section 3.1). |
| oracle data | Per branch: key → (sequencer ID → value), keys ranked by declaring capital and cut to the bound `C` (sections 3.2, 3.3). |
| commitment | blake2b-256 of the serialized oracle data, or empty (section 4). |

**"Oracle data" used to mean something else.** Until this release, "oracle data" was the name of the stem's tuple of the branch's derived aggregates (`ledger/lock_stem.go`: frozen coverage, transaction counts, baseline root), `OracleData` in the code. That tuple is renamed `DAGDeltaData` (section 10), and from this release "oracle data" means only the table defined here, whose commitment becomes one more element of that tuple. Documents and code from before the rename, the archive, the dagstore's schema 5 and older commits, use "oracle data" for the tuple. The spec was first written as "oracle values" and renamed on 2026-12-10.

## 1. Where the declaration lives

**Element 4 of the sequencer output's extension tuple.** The extension element (index 6 of a sequencer output, `ledger/seq_extension.go`) is inline data holding a tuple, added by library upgrade 7 so that later upgrades could add elements without changing the output's layout. Upgrade 9 uses elements 0 to 3 (lottery capital, M1, M0, the VRF key) and requires at least four; `_seqExtensionShape` reads no element past 3, so element 4 is free and unchecked today. It holds a serialized tuple, one element per pair, each element the bytes `key || 0x00 || value`. Element 4 absent, empty or not a well-formed tuple means an empty declared set.

The other places considered:

| Place | Why not |
|---|---|
| The sequencer data JSON (element 5, `seqdata`) | It holds the oracle configuration (section 6), not the values: it changes only by a set-params request and is carried unchanged from milestone to milestone, while values change every slot. JSON carries bytes only through an encoding and has no canonical form. |
| A new output element (index 7) | An inline-data constraint must evaluate to non-empty, so "no declaration" would mean the element's absence, and every later element would move. The extension tuple exists to avoid exactly that. |

`key || 0x00 || value` is at the same time the encoding and the sort key of a pair, so the canonical order is a plain byte comparison of the elements. Keys are printable ASCII and never contain 0x00 (section 2.1), so the first 0x00 of an element ends the key and the value may hold any bytes. It costs one byte per pair, against two or more for a nested tuple per pair.

## 2. The declared set of one output

### 2.1 Keys and values

There is no list of allowed keys: a list would take a protocol change to extend, and would make starting a new feed a matter of permission. A list's only use would be to keep negligent sequencers from filling the tables, and that is done here by bounds that hold for any key:

- **A key** is any string of 1 to 8 printable ASCII characters, bytes 0x21 to 0x7E (`MaxOracleKeyLen`): no space, no control character, nothing outside ASCII. A key is therefore its own readable name in JSON, the API, logs and the dagstore, with no encoding to agree on; two different keys never look alike, as Unicode or trailing spaces would allow; and a key never contains the 0x00 that ends it. Names such as `vote1`, or for a price the usual BASE/QUOTE form `BTC/USD`, are the convention.
- **A value** is any byte string of 1 to 255 bytes (`MaxOracleValueLen`). The protocol never reads what it means; a price, for example, would conventionally be an 8-byte float64.
- **One output** carries at most 256 pairs (section 2.2) within the output's own limit of 8,192 bytes, and **pays for them** through its storage deposit, which grows with the output's size (`MinimumStorageDeposit`, `ledger/sdeposit.go`).
- **One table** is bounded by `C` bytes (section 3.3), whatever the number of keys and sequencers.

The tables live outside the ledger state, which holds only their commitment (Purpose), so these bounds keep storage and traffic predictable rather than protect the state. Each bound is a release constant and part of the rule: changing one is a consensus change.

### 2.2 The canonical rule

Given the bytes of element 4, every node computes the declared set as follows:

1. Parse element 4 as a tuple of at most 256 elements (`tuples.TupleFromBytes(b, 256)`, which also refuses trailing bytes); if it does not parse, the set is empty. The limit is part of the rule: under another limit a long declaration would parse on one node and not on another.
2. Split each element at its first 0x00 byte into key and value; an element with no 0x00 byte is dropped.
3. Drop every pair whose key is empty, longer than 8 bytes or holds a byte outside 0x21 to 0x7E, or whose value is empty or longer than 255 bytes (section 2.1). A pair with an empty key or value is therefore a no-op.
4. Sort the remaining elements in ascending byte order of `key || 0x00 || value`.
5. Of the pairs sharing a key, keep only the last, the greatest in that order; identical pairs collapse into one. The relative order of what remains is unchanged.

Because no key contains 0x00, the order of step 4 is the order by key first, then by value: a key that is a prefix of another sorts first (`vote1` before `vote10`), and for one key the values are compared as byte strings, a shorter value sorting before a longer one that begins with it. Step 5 therefore keeps, for a repeated key, the greatest value. An honest sequencer writes each key once, sorted, so steps 4 and 5 change nothing; they make the result independent of what a dishonest one writes.

The result is a list of at most one pair per key, in key order. Its size is bounded by the 256-element limit and by the output's own limit (8,192 bytes, `MaxOutputSize`, `ledger/limits.md`).

## 3. The oracle data of a branch

### 3.1 Declarations

Let `B` be a branch and `S(B)` the non-branch sequencer transactions of `B`'s delta: those of its past cone not in its baseline's state (the set `PastCone.DAGDeltaValues` counts as `NumSeqTx`), branch transactions left out. For each sequencer ID `q` appearing in `S(B)`:

- the transactions of `q` in `S(B)` form one line of `q`'s chain (a past cone is conflict-free, so it holds one line of each chain) and are ordered by timestamp, which strictly increases along a chain;
- the **declaration** of `q` is the declared set (section 2.2) of the latest transaction of that line whose declared set is not empty, taken as a whole. Pairs in earlier transactions of the line do not count, even for keys the latest declaring transaction leaves out.

A transaction with an empty declared set is skipped, not taken as a withdrawal. That is what lets a sequencer declare once per slot (section 6): its later milestones in the slot carry nothing and leave the declaration standing. A sequencer whose line in `S(B)` declares nothing has no declaration and does not appear in the oracle data.

**Branches declare nothing.** Element 4 of a branch's sequencer output is not read. A branch is in no later branch's delta (it is the next one's baseline, or it lost its slot), so a declaration on it would only ever count in its own oracle data, beside the claims of the slot before. Leaving branches out keeps the table of the branch of slot `s` to what was declared in the history it adds, essentially slot `s − 1`.

Nothing is carried from one branch to the next. A sequencer appears in `B`'s oracle data only if one of its declaring transactions is in `B`'s delta: a sequencer that declares nothing in a slot has no values in that slot. Oracle data records what was declared in the new history, not a standing register. A sequencer's latest standing claim is in its chain output in the state, when its latest milestone declared.

The branch builder computes the same set from its own past cone before the branch exists. Since the branch declares nothing, no pre-seeding is needed.

### 3.2 Regrouping by key

The oracle data of `B` is the map key → (sequencer ID → value) built from the declarations: for every key `k` declared by at least one sequencer, the map from each such sequencer's ID to its value of `k`. Within a key the sequencer IDs are ordered ascending as 24-byte strings; the order of the keys is set by their ranking (section 3.3). Keys with no entry do not appear. Empty oracle data is the empty map.

**Colliding prefixes.** The table names sequencers by the first 8 bytes of their chain IDs (section 4). If several sequencers with a declaration share those 8 bytes, the rule for repeated keys applies to them: only the one with the greatest full chain ID is kept, and the others are left out, as if they had declared nothing. Every prefix in a table then names one sequencer.

### 3.3 Ranking and the size bound

The map of section 3.2 is unbounded: any number of sequencers may declare any number of keys. It is made bounded, still deterministically, by ranking the keys and cutting the ranked list.

**The capital of a declaring sequencer.** For a sequencer `q` with a declaration, let `o` be the sequencer output of the transaction its declaration comes from (its latest declaring transaction, section 3.1), and `t` that transaction's timestamp:

- its **capital** is `o`'s balance plus its frozen coverage at `t`, `ledger.Coverage(o, t)`, the weight the shared part of the score gives a chain (`kb/dag_semantics.md` §1.7);
- its **own capital** is `o`'s balance alone, without the delegations frozen to it.

Both are read off the output itself, as invariant D9 requires.

**The ranking.** For each key `k`, let `T(k)` be the sum of the capital of the sequencers declaring `k`, and `O(k)` the sum of their own capital. The keys are sorted by `T(k)` descending, then `O(k)` descending, then the key's bytes ascending. Every node gets the same order: the sums are exact integers (bounded by the total supply, so they do not overflow 64 bits), and the key's bytes settle every remaining tie.

**The cut.** The oracle data of `B` is the longest leading part of the ranked list whose serialization (section 4) is at most `C` bytes; the keys after it are left out of the table, with every value declared under them. `C` is 32 KiB (`MaxOracleDataSize`, 32,768 bytes). The size of the serialization only grows as keys are added, so this longest part is well defined, and a node finds it by adding keys in rank order until the next would not fit. One key's entry holds at most one value per sequencer, about 260 bytes at most, so it reaches `C` only when about 126 sequencers or more declare 255-byte values under that one key. If the top-ranked key alone exceeds `C`, the oracle data of `B` are empty, with an empty commitment: the cut never skips a key to keep a lower-ranked one. It needs well over a hundred sequencers declaring long values under one key.

What gets cut is what the capital behind it values least: a key a single small sequencer invents is the first to go, a key that sequencers holding most of the capital declare is the last. No list decides it.

The prefix collision rule of section 3.2 applies before the ranking, so a sequencer left out there adds no capital to any key.

The oracle data is defined only when every transaction of `S(B)` is available with its bytes (section 5). The result depends only on the transactions of `B`'s delta: it is deterministic in the sense of D1 of `kb/dag_semantics.md`, and it reads nothing but the past cone, as D9 requires.

## 4. Serialization and commitment

Non-empty oracle data serializes as one version byte followed by nested tuples in the encoding of EasyFL's `tuples` package (`TupleEditable.Bytes`, the element-length width the smallest that fits the longest element):

```
oracleData = version (1 byte) || tuple( D, K_1, ..., K_n )  n >= 1, at most C bytes in all, version byte included
D            = tuple( prefix_1, prefix_2, ..., prefix_m )        the dictionary: 8-byte prefixes of the sequencer IDs, m >= 1
K_i          = tuple( key_i, E_i1, E_i2, ..., E_ik )             keys in rank order (section 3.3), k >= 1
E_ij         = index_ij (2 bytes) || value_ij (1..255 bytes)     indexes ascending
```

- **The version byte** is the first byte of the serialized form, outside the tuple, so a reader learns the format from it without parsing anything else, and dispatches on it. This spec defines version 1. A reader that meets a version it does not know stops there and treats the oracle data as unreadable, which is not the same as a commitment mismatch. The version byte is part of what is hashed, stored, pushed and pulled. A new version is a consensus change and, unlike this release, needs an activation slot (section 9); from that slot, every branch's oracle data is serialized in the new version.
- **The dictionary** `D` lists, once each, the sequencers that appear in the table, that is those with a value under at least one key kept by the cut, each by the first 8 bytes of its 24-byte chain ID (`base.ChainIDLength`), in ascending order of the full ID.
- **An entry** `E_ij` names its sequencer by its position in `D`, a 2-byte big-endian index from 0, followed by the value. The index has a fixed width, so the entry splits without a separator. `D` is in the order of the full IDs, so entries ordered by index are ordered by sequencer ID, as section 3.2 requires.
- **Limits.** The bound `C` keeps every tuple far below the 16,383 elements a tuple can hold and `D` within the 2-byte index.

Why a dictionary of prefixes: a sequencer is written once per table, in 8 bytes, and each of its entries costs 2 bytes for the reference, so the IDs no longer dominate a table of short values. With four keys, two 1-byte votes and two 8-byte prices, and every sequencer declaring all four, the table is about 3.9 KB per branch at 100 sequencers (the dictionary 0.9 KB of it), about 33 MB per day at one branch per slot of about 10 s, against 11.8 KB with the full ID in every entry.

**Prefix to chain.** The table names sequencers by prefix, not by full ID. A reader maps a prefix to its chain ID through the branch's delta, or keeps a cache of prefix → chain ID, as any front end can: the set of sequencers changes slowly, so the cache is small and almost always hits. Two declaring chains sharing a prefix in one table by chance has probability about N²/2⁶⁵ per branch, negligible. When it happens, all but one of them drop out of that table (section 3.2): their values disappear for that branch, as if not declared, and the table stays deterministic and unambiguous. Doing it on purpose, to suppress another sequencer's values, means making a chain that shares its 8-byte prefix and has a greater full ID: about 2⁶⁵ hashes.

The other forms considered: the full ID in every entry (largest), a dictionary of full IDs (repeats about 2.4 KB of IDs per branch, almost all the same from one branch to the next), and an adaptive prefix from 4 bytes (smaller still, but its length varies from table to table).

The **commitment** is `blake2b-256(oracleData)`, 32 bytes, or empty when the oracle data is empty. Empty oracle data has no serialization and is not stored. Element 5 of the stem has three states, which readers keep apart:

- **present, 32 bytes:** the branch commits to this oracle data;
- **present, empty:** the branch commits to there being no oracle data;
- **absent** (the tuple ends with the baseline root, element 4, as before this release): the branch commits to nothing, and its oracle data is **uncommitted**. Nodes neither check nor store it, and the API and the dagstore report the branch as uncommitted, not as empty.

The reference builder always writes element 5, empty when there is no oracle data. A builder that leaves it out loses the slot's oracle data all at once; it cannot drop or change one sequencer's values, since any element it writes must match.

**On the branch, in the ledger state.** The commitment is element 5 of the stem's `DAGDeltaData` tuple (output index 3 of the stem, `ConstraintIndexChain`). The stem is an output, so the commitment is part of the branch's ledger state, not only of the branch transaction: the state commits to the oracle data, and its inclusion can be proven from the state alone, without the transaction. That tuple is the branch's set of derived values that nodes already recompute and check in `enforceStemValues`; it is read element by element, with absent elements read as empty, so that values can be appended without changing any EasyFL arity, and an empty element costs nothing. The dagstore already reads `DAGDeltaData` into its branch row (schema 5).

### 4.1 Version 2: the tuple tree and its root (built, not active)

Version 1 commits to the whole table at once: proving one value means showing every value. Version 2 carries the same table, the same dictionary, ranking and cut rule, in a form whose commitment proves one key's values with the hashes of the others. It is built and tested in `ledger/oracle`, but nodes keep producing, checking, storing and serving version 1; a later release switches to version 2 from a slot it sets (section 9).

```
oracleData = version (1 byte, 2) || tree                         at most C bytes in all, version byte included
tree       = tuple( D, V )
D          = tuple( prefix_1, prefix_2, ..., prefix_m )          as in version 1, m >= 1
V          = tuple( V_1, V_2, ..., V_j )                         keys in rank order, j >= 1
V_k        = tuple( key_k, value_k1, value_k2, ..., value_km )   exactly 1 + m elements; value_ki is the value of the
                                                                 i-th sequencer of D under key_k, an empty element when it has none

commitment = H( H(D) || H(V_1) || H(V_2) || ... || H(V_j) )      H = blake2b-192, 24 bytes; empty when there is no oracle data
```

- **The version byte** stays the first byte, outside the tree; the tree is `oracleData[1:]` and the root commits to the tree. The version a branch uses is fixed by its slot once a release sets the switch, so the byte is a convenience for readers of stored blobs, not something the root needs to cover.
- **A key's values** `V_k` hold the key and then one element per position of `D`, the empty element meaning "no value": a declared value is never empty, so the positions line up with `D` without any index. A `V_k` with any other number of elements than 1 + m is malformed. "No element" occurs only at the root: oracle data with no key has no serialization, as in version 1.
- **Fixed depth.** The tree does not carry its depth: every reader knows the schema (root, then `D` and `V`, then each `V_k`), parses and hashes by it, and reads every tuple with an explicit maximum element count (16,383, the most a tuple can hold). A reader of one value parses only the tuples on its path (`tuples.AtPath`).
- **Canonical.** A reader refuses a tree that breaks any rule: the depth, the element counts, a dictionary not strictly ascending or with a member no key uses, an invalid or repeated key, a value over 255 bytes, a key with no value, a size over `C`, or an encoding other than the one the tuples package writes for the same elements.
- **The root.** `H(D)` and each `H(V_k)` are plain hashes of their serialized bytes, and the root hashes their concatenation (`tuples.MerkleRoot`). Its preimage is 24 times (1 + j) bytes long, which gives the number of keys; no prefix marks the level, since a verifier always knows which level it hashes. 24 bytes is the state trie's hash size.
- **Proof of one key's values.** `D` and `V_k` with the hashes of `D` and of every key tuple rebuild the root, checked against element 5; the stem output is proven against the branch's state root as for version 1. The proof grows by 24 bytes per key. `H(V_k)` is a plain hash, not a tree of its own, so a proof carries a key's values whole.
- **Size and the cut.** The cut keeps its rule, measured on the version 2 size: a key adds its `V_k`, and each sequencer it brings into `D` adds 8 bytes to `D` and an empty element to every earlier `V_k`, so the size only grows as keys are added. A value costs its length byte and nothing for a reference, so a table of short values is smaller than in version 1 (four keys of 1, 1, 8 and 8 bytes declared by 100 sequencers: about 3.1 KB against 3.9 KB), while a key few of many sequencers declare costs one byte per sequencer without a value. The two versions can therefore cut the same ranking at different places.

## 5. Validation

When element 5 of a branch's `DAGDeltaData` is present, `enforceStemValues` computes `B`'s oracle data and its commitment and compares: the element must be exactly the computed commitment, 32 bytes or empty. From the enforcement slot (section 9) a mismatch rejects the branch (`errStemValueMismatch`) and is logged in the computed-versus-declared block with the others; before it the branch is accepted, the mismatch logged as a warning naming the branch and both commitments, and no oracle data is stored for it. When element 5 is absent, the branch is not rejected for it on either side of the slot.

The check is made where and when the `NumSeq` check is made, on the same set of transactions: it adds no case to the snapshot boundary or floor substitution (`kb/dag_semantics.md` §2.4). **Defined only on a complete delta.** A declaration exists only in a transaction's bytes, so the oracle data of `B` is defined only when every transaction of `S(B)` is available with its bytes. When one is not, they are not defined, and the node gives no verdict on the commitment: it neither accepts nor rejects the branch on it. In attachment this is the brief case of a vertex left without its body by a concurrent reattachment (the case `sharedPart` meets, returning `ok = false`); the attacher returns the existing transient error (`ErrAttacherTransientStaleState`) and attaches the branch again later, when the delta is complete.

The computation is part of the one pass over `B`'s delta that already yields the counts (section 10), parsing one extension element per sequencer transaction and reading the capital of each declaring sequencer's output. The ranking sorts the distinct keys, at most 256 per declaring sequencer, and the cut serializes at most until `C` is reached.

### 5.1 Addition to `kb/dag_semantics.md`

Approved by the user and applied in §1.7, after the shared part: first on 2026-12-06, amended twice on 2026-12-08, when the list of accepted keys was dropped and when the activation slot was dropped, and renamed from "oracle values" on 2026-12-10. As it reads now:

> **Oracle data of a branch** (from the node release that introduces it, the commitment enforced from a slot that is a constant of that release, `kb/oracle_data.md`; not the stem's tuple once called oracle data, now `DAGDeltaData`): the map key → (sequencer ID → value) derived from the declarations in the sequencer outputs of the non-branch sequencer transactions of `B`'s delta, each sequencer's declaration being the declared set of its latest transaction in the delta that declares anything; its keys are ranked by the capital of the sequencers declaring them, read off their sequencer outputs, and the ranked list is cut to a fixed size bound. It is a function of `B`'s delta only (D1, D9). A branch may commit to it on its stem; if it does, it is invalid from that slot when the commitment differs, a mismatch before it being only logged, and if it does not, its oracle data is uncommitted. It enters no other value: not coverage, the score, eligibility, health or the latest reliable branch.

**Amendment of 2026-12-13, approved by the user and applied in §1.7** (section 9's enforcement slot). In the bullet above, "(from the node release that introduces it, with no activation slot," becomes "(from the node release that introduces it, the commitment enforced from a slot that is a constant of that release,", and "if it does, it is invalid when the commitment differs" becomes "if it does, it is invalid from that slot when the commitment differs, a mismatch before it being only logged".

## 6. The sequencer

**Where values come from** is sequencer policy, not consensus: the protocol only reads what ends up in element 4, and how a sequencer produces it is up to the sequencer.

**This version: static values from the sequencer data.** The reference sequencer reads its oracle configuration from the **sequencer data**, the JSON of element 5 of its own sequencer output (`seqdata.SequencerData`), so the configuration travels with the chain, whatever node runs it. The controller sets it by a set-params request (`proxi node sequencer set-params`, section 10). A new key `oracle` holds one entry per oracle key:

```json
"oracle": {
  "vote1": "y",
  "vote2": {"value": "n", "until_slot": 460000}
}
```

- **A string** is a static value, declared as long as the entry stays. A UTF-8 string, or `0x` followed by hex for raw bytes.
- **An object with `value` and `until_slot`** is declared in milestones of slots up to `until_slot` inclusive; after that the entry is a no-op until the controller removes or replaces it.

Keys that are not 1 to 8 printable ASCII characters, empty values and values longer than 255 bytes are left out by the sequencer, as the canonical rule would drop them anyway. Builds that do not know the key `oracle` keep it unchanged (`SequencerData.extra`). The sequencer data is in the ledger state and readable by anyone, so anyone can see what a sequencer is configured to declare.

**The node config.** The reference sequencer also reads a `sequencer.oracle` section of the node config, in the same format. It applies to the keys the sequencer data does not configure; a key set in both is declared with the sequencer data's value. It stays on the node and is never written to the ledger.

```yaml
sequencer:
  oracle:
    vote1: "y"
```

**Later.** Values fetched from a source (a URL polled every slot, a price converted to the key's encoding, a value no longer declared once stale), with the node config as the place for a source that needs a secret, come when a price or other feed is needed. The format above leaves room for them: a source is an object with `source` instead of `value`.

**The output size limit.** A sequencer output may not exceed 8,192 bytes (`MaxOutputSize`), and the declaration counts toward it beside the sequencer data and the rest of the output. The sequencer makes sure of it: if adding the declaration would take the output over the limit, the milestone carries no declaration and the sequencer logs a clear warning naming the size. The limit itself does not change.

**What the builder writes: once per slot.** The first non-branch milestone of the slot carries the sequencer's full current set in element 4 (a branch declares nothing, section 3.1, so where the sequencer's first transaction of a slot is its branch, the milestone after it declares). More precisely, a non-branch milestone carries the set, already canonical (keys sorted, each once, values within limits), **unless its chain predecessor is a non-branch milestone of the same slot**; then element 4 is left out. The builder looks at its predecessor only, with no walk: a milestone after the slot's first one extends a milestone of the slot, and the first one extends a milestone of an earlier slot or the sequencer's branch. In the normal case only the first milestone after the branch declares. Two cases make the sequencer declare again in the same slot, and both are needed:

- its line changed: the sequencer left a milestone that lost (for example one built on a branch that lost the slot) and continues from an earlier output, an output of an earlier slot or a branch, so it declares again by the rule above;
- the values changed within the slot and the sequencer wants the new ones to count. This is optional: the latest declaring milestone in the next branch's delta is the one that counts.

A sequencer whose declaring milestone never enters the next branch's delta has no values in that slot. That is the intended behaviour: a value is declared in a slot only if the sequencer put it there and the network took it in. Branches carry an empty element 4.

**The branch.** The branch builder computes the oracle data of its own past cone (section 3.1) and writes the commitment as element 5 of the stem's `DAGDeltaData`, in `SeqTxBuilder.buildStemLock`, beside the counts. The txbuilder is shared by every sequencer version, so `v2` and `v3` both get it.

## 7. The txstore

A node that attaches a branch with non-empty oracle data writes the serialization to the txstore under the 33-byte key `txid(B) || 0x4F` ('O'), from the attacher's wrap-up. Every branch attached as good gets its entry, competing branches of one slot included, each under its own ID.

- **Writing.** The txstore gets a method that takes a branch's txid and the blob, beside the one for transaction bytes (`global.TxBytesStore`, implemented by the txstore, the txstore writer and the dummy store). The write goes through the txstore writer's queue and cache, together with transaction bytes, in the same batches. The branch's bytes and its oracle data are not written atomically; nothing needs them to be. Writing an entry that exists already is a no-op, so a branch attached again changes nothing.
- **Unavailable values.** A node that did not compute a branch's oracle data (a branch taken in sync against a floor, or one the node never attached) has no entry for it, and does not fetch one: oracle data may be unavailable on any node.
- **Purge.** The key begins with the branch's txid, so it falls under the slot's prefix: `DeleteSlot` and the dagstore's purge of the nodes' txstore remove it with the slot, with no new code.
- **Prefix readers.** Every reader iterating the txstore by prefix must skip keys that are not 32 bytes long. `BranchesInSlot` already does (`base.TransactionIDFromBytes` refuses them); the others are to be checked when this is built: the DAG explorer (`/api/slot`), `proxi db txstore`, `txstore/conewalk`, and the dagstore's branch listing for feeders.
- **Checking a copy.** An entry is checked by hashing it against the branch's commitment, so it can come from anywhere.
- **Pulling.** A new pull message type, 5 (`PullOracleData`), asks for the oracle data of a branch by txid. Its structure is the same as the pull of transactions, the type byte and the txid; the answer is message type 6 (`OracleData`), the type byte, the txid and the serialized oracle data. Only the dagstore sends it. A node answers from its txstore, never from a cache, and does not answer when it has no entry; a dagstore answers from its own table. Nodes never pull oracle data from each other.
- **API.** Two calls: the oracle data of a branch by its txid, and the oracle data of the latest reliable branch. Both return the table as a map key → (chain ID → value), with full chain IDs, and each declaring sequencer's name and capital (balance plus frozen coverage, the ranking's weight) in the branch's state; `back=1` takes the previous branch on the lineage instead. A node without the entry, or with an entry that does not match the commitment, answers with the API's usual error object; a branch whose stem has no element 5 is reported as uncommitted (`committed: false`), and one committed to empty oracle data with no values. No inclusion proof is served.
- **Prefix cache.** Every 8-byte prefix in a table must resolve to its full chain ID. The node keeps a cache for this alone, prefix → chain ID, separate from the tippool. When a table holds a prefix the cache does not know, the node looks it up with the state reader (`Readable.IterateChainTipsWithPrefix`, `ledger/multistate/state.go`, which finds the chains whose ID begins with the prefix) and adds the result. The cache is not tied to one state: it keeps chain IDs learned from different states, including chains since gone from the latest one, and an entry is retired by a TTL after it was last used. If a prefix still does not resolve, the oracle data of that branch is treated as unavailable: the API answers as for a missing entry, and the node logs an error naming the branch and the prefix.

## 8. The dagstore

The node pushes transactions to its dagstores after stage 2, before attaching them (dagstore `SPEC.md` §5.2), so a branch's oracle data does not exist yet when its bytes are pushed. It travels separately:

- **Push.** After queueing the entry (section 7), the node sends `(branch txid, oracle data)` to its trusted dagstores as message type 6 (`OracleData`) of the pull protocol, the reply type of the pull below, through the same bounded per-peer queue.
- **Check.** The dagstore hashes the bytes and compares them with element 5 of the branch's stem; until the branch's bytes are there the pair waits in intake. A mismatch is dropped and the feeder logged, as a wrong branch listing is.
- **Store.** One row per branch: `branch_oracle(branch, bytes)`, kept and pruned with the branch.
- **History.** The dagstore pulls oracle data (section 7) for the walk of history, for any branch whose values did not arrive by push, and for replication between dagstores (a dagstore as feeder answers from its own table). A feeder without the entry does not answer; the dagstore asks another, and a branch whose values no feeder holds stays without them.
- **Prefixes.** The dagstore already holds the full historical list of chain IDs (its `chain` dictionary, with each chain output's kind in `chain_output`), so it resolves every 8-byte prefix from its own tables, with no cache and no state. It only checks that the chain found is a sequencer chain: a prefix matching no sequencer chain is treated like a value that does not resolve on a node (section 7), and logged. It stores the full ID, so its queries are by chain.
- **Indexing: to be decided.** The natural candidate is one row per entry, `oracle_value(branch, slot, key, sequencer, value)`, indexed on `(key, slot)` and on `(sequencer, key, slot)`, for the canonical lineage only. It answers "the values of key k over a range of slots" and "what sequencer q claimed for k".

The dagstore's spec is in its own repository (`lunfardo314/dagstore`, `SPEC.md`); this section is what its change has to cover.

## 9. Release, with an enforcement slot

A node release, v1.9.4. No library upgrade and no new EasyFL symbol: the extension tuple and `DAGDeltaData` already have room, and nothing in the ledger reads either new element. Everything applies as each node upgrades, except the rejection of a branch whose commitment does not match, which waits for a slot.

**What applies at once.** Nodes without the release read `DAGDeltaData` element by element and ignore anything past element 4 (`OracleDataFromBytes`, `ledger/lock_stem.go`), so they accept a branch carrying element 5, and all nodes store the same stem bytes, so the state root does not depend on which release a node runs. Nodes with the release accept a branch from a builder without it, since an absent element 5 is not checked. Sequencers may declare from the moment they upgrade: builders without the release ignore element 4 and write no commitment, and that branch's oracle data is simply uncommitted. Upgraded nodes compute, store and serve the oracle data from the start. Wallets are unaffected.

**Why the rejection waits for a slot.** Rejecting a mismatching commitment is a stricter rule than an earlier release has: a node of that release ignores element 5 and accepts the branch. No honest builder writes a wrong commitment, but a sequencer able to win a branch could write one on purpose, and while both releases run, the old nodes would follow that branch and the new ones refuse it, a split between versions. So the release carries a constant, `OracleEnforcementSlot` (`core/attacher`), read per branch slot like the other release constants: before it a mismatch is logged and the branch accepted, with no oracle data stored for it; from it the branch is rejected. The constant binds every node of the release alike; it is never a local setting, since nodes set differently would split on the same branch in the same way. The slot is 542000, Monday 2026-12-21 12:13:38 UTC, a week after the release, v1.9.4; every node must run v1.9.4 or later before it, since a node still on an earlier release accepts branches the network rejects from then on. The window before the slot doubles as an observation period: a determinism bug found there, by a mismatch logged on honest branches, is fixed in a later release that moves or cancels the slot.

**What else would need a slot.** A later stricter rule (an absent element 5 is invalid) and a new serialization version (section 4): in both, nodes on different releases would disagree about branches that some of them accept.

**The switch to version 2** (section 4.1), when a release schedules it: from a slot set in that release, builders serialize and commit in version 2 (element 5 then 24 bytes), and nodes compute, check, store and serve version 2 for branches of that slot onward, version 1 before it. Every node must run that release before the slot, since a node of an earlier release computes the version 1 commitment and, the enforcement slot being past, rejects every branch with oracle data. Stored version 1 blobs stay readable by their version byte. Not scheduled.

Tests: the canonical rule on hostile inputs (unsorted, repeated keys, 0x00 inside values, a key with no separator, a 9-byte key, a key with a space or a non-ASCII byte, a 256-byte value, a malformed tuple); the latest declaring transaction of a chain line taken as a whole, later empty milestones skipped and earlier keys not carried; a branch's element 4 ignored; two declaring sequencers sharing an 8-byte prefix, only the one with the greater full ID kept; the ranking by capital, own capital and key bytes, ties included; the cut at exactly `C` bytes and one byte over, and a delta of many sequencers declaring many keys cut to `C`; the builder declaring once per slot and again after its line changed; the serialization against fixed vectors, version byte included, so other implementations (the dagstore, a Rust reader) can be checked; for version 2 also the root against a fixed vector and an independent hash, hostile trees refused (wrong depth, a `V_k` with too few or too many elements, an empty or unused dictionary member, a repeated key, a key with no value, oversize, a non-canonical encoding), a lazy read of every value, a proof of every key and tampered proofs refused, and the cut checked against the reference and at the exact bound as for version 1; a branch with a wrong commitment logged and accepted before the enforcement slot, with no oracle data stored, and refused from it, with no element 5 accepted on both sides and its oracle data uncommitted, with an empty element 5 accepted only when there is nothing to commit to; a stem with element 5 parsed by today's `OracleDataFromBytes`; competing branches with different oracle data; the txstore entry purged with its slot and skipped by every prefix reader; core tests under `-race`.

## 10. Implementation notes

**Rename `OracleData` to `DAGDeltaData`, first.** The stem's tuple of derived aggregates is unrelated to oracle data, and the name now belongs to the table of this spec. The rename ships before the rest or in the same release, so that "oracle data" never means both at once. Renamed with it: the type `ledger.OracleData` and `OracleDataFromBytes`, the methods `Output.OracleData` and `MustOracleData`, `txbuildercore.OracleElementsFromBytes` (to `DAGDeltaElementsFromBytes`), the printed form `oracleData(...)` and the "oracle block" of `enforceStemValues`' mismatch log, the API's error "branch … carries no oracle data" (`api/server/server.go`), and the comments that name it (`ledger/lock_stem.go`, `ledger/output.go`, `ledger/genesis.go`, `ledger/multistate`, `ledger/txbuildercore/library_proof.go`, `core/attacher`, `core/vertex/past_cone.go`, `sequencer/txbuilder_seq`, `api`, `api/chain_explorer`); and in the live documents `kb/library_proof.md` and `kb/library_upgrade9.md` (its `numSeq` "in the branch stem's oracle data"). The archive keeps the old name. The bytes do not change, so the rename is no consensus change and may ship before the rest. The dagstore imports these packages and takes the new names when it moves to a proxima commit carrying them; its code (`store/facts.go`'s `Oracle *ledger.OracleData`, `api/lists.go`, the comments of `store/schema.go`), its migration tool's log and its `SPEC.md`, which speaks of "the stem's oracle data", move to the new name there, before the dagstore stores any oracle data in the new sense.

**The Go type of the table** gets its own name, `oracle.Data` in `ledger/oracle`, and not the freed `ledger.OracleData`: code built against the old struct then fails to compile instead of reading the wrong thing, which matters for the dagstore, pinned to proxima commits.

**One package, `ledger/oracle`.** The bounds, the canonical rule, the per-branch derivation from a set of declaring transactions with their capital, the ranking and the cut, the serialization and its parser: pure functions with no dependence on the `ledger.L()` singleton, imported by the node, the sequencer, `proxi` and the dagstore alike.

**The extension tuple.** The sequencer output's extension tuple is built by one Go helper, `SeqExtensionWithCapitalBytecode` (`ledger/seq_extension.go`), which writes elements 0 to 3 today. Its signature gets one more argument, the declaration: `SeqExtensionWithCapitalBytecode(elem0 []byte, f SeqCapitalFields, vrfKey ed25519.PublicKey, declaration []byte)`. The declaration is written as element 4; with `nil` element 4 is left out, so an output that declares nothing is byte-equal to one built today. A reader `SeqOracleDeclarationOf` returns element 4 the way `SeqVRFKeyOf` returns element 3.

**One pass over the delta for all its values.** `PastCone.NumNewTransactionStats` (`core/vertex/past_cone.go`) walks the delta once for the three counts of `DAGDeltaData` (`NumConfirmedTransactions`, `NumSeqTransactions`, `NumSeq`). It is replaced by one function, `PastCone.DAGDeltaValues`, that makes the same walk and also collects each sequencer's latest declaring transaction and the capital of its sequencer output, returning the counts and the oracle data (serialized, with their commitment) together, or `ok = false` when a body it needs is missing (section 5). The verifier (`enforceStemValues`) and the branch builder (through the attacher's wrapper, `DAGDeltaValuesInPastCone`, which the proposer calls with its own sequencer ID; when it reports `ok = false` the proposer drops that branch proposal as not good enough and tries again) both call it, so builder and verifier compute every delta value the same way. Besides saving a second walk, the counts and the oracle data then shares one way of handling a vertex that is briefly incomplete in an otherwise solid past cone, instead of two. The frozen coverage and the baseline root come from elsewhere and stay where they are.

**The command line for oracle configuration.** `proxi node sequencer set-params` (alias `seq`) gets a separate path for oracle entries, beside the existing per-field flags and `--json`. It changes only the `oracle` key of the sequencer data, leaving every other field as it is:

```
proxi node seq set-params --set-oracle-value <key>:<value> [--until-slot <slot>]
proxi node seq set-params --remove-oracle-value <key>
```

- `--set-oracle-value` sets a static value: the key up to the first `:`, the value after it, as a UTF-8 string or `0x` followed by hex. It may be repeated in one command. A key containing `:` cannot be set this way; `--json` sets any key.
- `--until-slot` makes every value set by the command an object `{"value": ..., "until_slot": <slot>}`: declared up to that slot inclusive, a no-op after it. Without it the value is a plain string, declared until removed.
- `--remove-oracle-value` removes the entry for a key, of any kind. It may be repeated.
- `proxi` refuses a key that is not 1 to 8 printable ASCII characters, an empty value or one longer than 255 bytes, and an `--until-slot` already past.
- Each command is one set-params request, at its usual fee.

This covers voting: a sequencer operator votes with `--set-oracle-value vote1:0x01 --until-slot <end of the vote>`, changes the vote by setting the key again, and withdraws it with `--remove-oracle-value vote1`. `proxi node sequencer info` lists the oracle entries of the sequencer data, each key with its value and its until slot (or "until removed"), and marks an entry of a shape the build does not know as not declared (`seqdata.OracleEntryValue`). What was declared and taken in by a branch is read from the oracle data itself, on the `/oracle_data` page or through the API; no `proxi` command reads or tallies oracle data.

**Documentation.** The sequencer operator guide on the docs site gets a section on voting with oracle data, and `ARCHITECTURE.md` a mention.

**Not in this version:** metrics, sources (section 6), and any inclusion proof in the API. Price keys need no protocol change: any sequencer may declare one.

**Where it is built.** `ledger/oracle` (canonical rule, ranking, cut, serialization, parser; version 2 in `format2.go`, on the easyfl helpers `tuples.AtPath`, `tuples.Hash` and `tuples.MerkleRoot`, used by nothing else yet); `ledger/seq_extension.go` (element 4) and `ledger/lock_stem.go` (element 5); `core/vertex/past_cone.go` (`DAGDeltaValues`); `core/attacher` (`checkConsistencyBeforeWrapUp`, `enforceStemValues`, the store call at wrap-up); `sequencer/seqdata` (the `oracle` key), `sequencer/txbuilder_seq` (declaration and size guard), `sequencer/config.go` (`sequencer.oracle`), `sequencer/v3/task` (proposer and warning); `txstore` and `core/core_modules/txstore_writer` (the entry); `peering/dagstore.go` (message types 5 and 6) and `core/workflow` (answer and push); `api/server/oracle.go` (`/api/v1/get_oracle_data[?branch=<txid>][&back=1]` and the prefix cache); `api/oracledata` (the `/oracle_data` page: keys folded, ranked by declaring capital, each unfolded into its declarations by capital, with ASCII, hex and integer or float display, refreshed every 10 s); `proxi node seq set-params` (the flags). Tests: `ledger/oracle`, `sequencer/seqdata/oracle_test.go`, `txstore/oracle_data_test.go`, and in `tests/oracle_data_test.go` sequencers voting end to end and the attacher's check of an honest, a wrong and an absent commitment.

## 11. Open questions

Decided 2026-12-06: keys up to 8 bytes; the 256-element parse limit (section 2.2); a sequencer's declaration is its latest declaring transaction's set as a whole, declared once per slot (sections 3.1, 6); sequencers in a dictionary of 8-byte chain ID prefixes, referenced by 2-byte indexes (section 4); oracle data written beside transactions in the txstore, pulled only by the dagstore, never waited for (sections 7, 8); static values from the sequencer data only in this version (section 6); the release after v1.9.0 (section 9). Decided 2026-12-08: no list of allowed keys; values up to 255 bytes; keys ranked by declaring capital, own capital and key bytes, and the ranked list cut to `C` bytes (sections 2.1, 3.3); the `kb/dag_semantics.md` amendment approved and applied (section 5.1); a leading version byte, version 1 (section 4); `C` is 32 KiB, about 270 MB per day of txstore for a table always at the bound, and a top-ranked key larger than `C` makes the oracle data empty (section 3.3); no activation slot, element 5 optional, an absent element leaving the branch's oracle data uncommitted (sections 4, 5, 9).

1. **Indexing in the dagstore** (section 8).

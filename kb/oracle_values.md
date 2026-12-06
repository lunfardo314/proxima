# Oracle values

> **SPEC, not built. Draft of 2026-12-06 on `feat/oracle-values`.** A node release with an activation slot: no library upgrade, no EasyFL symbol, no change of any output's layout. Sequencers declare key/value pairs in their sequencer outputs; for every branch, each node derives from the branch's delta a deterministic table key → (sequencer ID → value), the **oracle values** of the branch; the branch commits to its hash on its stem, and a node refuses a branch whose commitment does not match, as it refuses a wrong `NumSeq`. Nodes keep the serialized table beside the branch in the txstore, and push it to the dagstore. Open questions in section 11 (key length and declaration rule decided 2026-12-06). Read before touching the sequencer output's extension tuple, the stem's `DAGDeltaData` tuple, `enforceStemValues` or the txstore key space.

## Summary

- **Declaration.** A sequencer output may carry a collection of key/value pairs in element 4 of its extension tuple (`SeqExtensionFixedIndex`, 6). The ledger does not read it. Each node reduces it to the **declared set** by one deterministic rule: unknown keys, empty values and values longer than the key's maximum are dropped, and of pairs sharing a key the greatest remains.
- **Per branch.** For a branch `B`, the non-branch sequencer transactions of `B`'s delta are grouped by sequencer ID. Each sequencer's **declaration** is the declared set of its latest transaction there that declares anything, taken as a whole. Regrouped by key, this gives the **oracle values** of `B`: key → (sequencer ID → value), keys ascending, sequencer IDs ascending within a key. A sequencer declares once per slot; one that does not declare in a slot has no values in the next branch.
- **Commitment.** The stem of `B` carries, as element 5 of its `DAGDeltaData` tuple, the blake2b-256 hash of the serialized oracle values, or an empty element when there are none. Nodes recompute it in `enforceStemValues`; a mismatch rejects the branch.
- **Storage.** After `B` is attached, the node writes the serialized oracle values to the txstore under the key `txid(B) || 0x4F`, deleted with its slot, and pushes them to its dagstores. Anyone holding `B` can check a copy against the commitment without recomputing it.
- **What it is not.** Oracle values feed no consensus value: not coverage, the score, eligibility, the lottery, health or the latest reliable branch. A sequencer may declare anything; the values are its own claims, and the protocol only fixes, for every branch, which claims were made.

## Purpose

**Turn feeds from the outside world into data the ledger commits to.** Data about the outside world, such as a price, an opinion or an event, is not deterministic: two observers may see different values at different times. Oracle values turn such feeds into deterministic data. Every node derives the same table for a branch, the branch commits to its hash on its stem, and the stem output is part of the branch's ledger state. Inclusion is therefore provable to anyone holding the branch: a Merkle proof of the stem output against the branch's state root (as `kb/library_proof.md` does for the upgrade output), then the hash of the table against the commitment.

**Sequencers are the natural feeds.** Every sequencer has something at risk: its capital, its chain and its income from sequencing. Its claims are subjective, and the protocol does not pretend otherwise. What it fixes is which claims were made: the table records who claimed what in every slot, and each sequencer's capital can be read from the DAG beside it (for example the coverage of its latest milestone, or the lottery capital of upgrade 9). The table carries no weights of its own, so it chooses no weighting for its readers. On that basis claims can be weighed by capital, and sequencers can be rewarded for useful feeds and penalised for forged ones, off-chain or on L2.

**Not a matter for L1 covenants.** No UTXO covenant reads oracle values, and nothing in the ledger enforces their quality. Deterministic, provable data on the ledger is what opens the use cases, off-chain and on L2.

**Open to any design.** How oracle values are used, and how claims are combined, weighed, rewarded or penalised, is left entirely to whoever uses them: this spec provides the deterministic, committed data and nothing more. The examples below show the kind of uses in view; none of them is part of the protocol.

- **Signalling on protocol upgrades (the use envisaged first).** Sequencers declare whether a proposed upgrade is acceptable to their operator, under keys such as `vote1`. Proxima is in effect owned by the majority of its tokens, and sequencers act for the capital behind them, so whoever proposes a protocol update can read the support behind it, slot by slot, and take it into account, for instance weighed by capital.
- **Price feeds for DeFi.** An L2 rollup uses oracle values as a price oracle, in the style of Chainlink. Each sequencer declares the price it observes, for example of PROX/BTC; the rollup reads the committed, now deterministic prices and derives its own value from them, for instance an average over slots and sequencers, a capital-weighted median, or anything else, and may reward or penalise each sequencer by the quality of its data.
- **Other feeds and events**, under keys added to the list as uses appear.

## Terms

| Term | Meaning |
|---|---|
| oracle key | A byte string from the static list of accepted keys (section 2.1). |
| pair | One key/value pair as written in a sequencer output: the bytes `key \|\| 0x00 \|\| value`. |
| declared set | The pairs of one sequencer output after the canonical rule (section 2.2): at most one pair per key, in canonical order. |
| declaration | Per sequencer ID and branch: the declared set of that sequencer's latest declaring transaction in the branch's delta (section 3.1). |
| oracle values | Per branch: key → (sequencer ID → value) (section 3.2). |
| commitment | blake2b-256 of the serialized oracle values, or empty (section 4). |

The stem carries a tuple of the branch's derived aggregates (`ledger/lock_stem.go`: frozen coverage, transaction counts, baseline root), today named `DAGDeltaData` in the code. It is not the same thing as the oracle values; this spec adds the commitment to it as one more element, and renames it `DAGDeltaData` so the two names no longer collide (section 10). The spec uses the new name throughout.

## 1. Where the declaration lives

**Element 4 of the sequencer output's extension tuple.** The extension element (index 6 of a sequencer output, `ledger/seq_extension.go`) is inline data holding a tuple, added by library upgrade 7 so that later upgrades could add elements without changing the output's layout. Upgrade 9 uses elements 0 to 3 (lottery capital, M1, M0, the VRF key) and requires at least four; `_seqExtensionShape` reads no element past 3, so element 4 is free and unchecked today. It holds a serialized tuple, one element per pair, each element the bytes `key || 0x00 || value`. Element 4 absent, empty or not a well-formed tuple means an empty declared set.

The other places considered:

| Place | Why not |
|---|---|
| The sequencer data JSON (element 5, `seqdata`) | It holds the oracle configuration (section 6), not the values: it changes only by a set-params request and is carried unchanged from milestone to milestone, while values change every slot. JSON carries bytes only through an encoding and has no canonical form. |
| A new output element (index 7) | An inline-data constraint must evaluate to non-empty, so "no declaration" would mean the element's absence, and every later element would move. The extension tuple exists to avoid exactly that. |
| `TxConstraints` of the sequencer transaction | Keeps the bytes out of the ledger state, but the declaration would no longer be readable from the sequencer's current output: a wallet or a light reader could not see what a sequencer currently claims without the DAG. The state cost of the output placement is small: only a chain's latest output is in the state, so at most one declaration per sequencer. |

`key || 0x00 || value` is at the same time the encoding and the sort key of a pair, so the canonical order is a plain byte comparison of the elements. Accepted keys contain no 0x00 byte (section 2.1), so the first 0x00 of an element ends the key and the value may hold any bytes. It costs one byte per pair, against two or more for a nested tuple per pair.

## 2. The declared set of one output

### 2.1 Accepted keys

A static list in the code, `OracleKeys`. Its only purpose is to cap the set of keys that count, so nobody can fill the tables with keys of their own choosing:

```go
type OracleKey struct {
	Key         string // 1..MaxOracleKeyLen bytes of printable ASCII (0x21-0x7E): the key is its own readable name
	MaxValueLen byte   // 1..255: a longer value is dropped
	Description string // what the value means and how it is encoded; informational
}
```

`MaxValueLen` bounds each key to the size its values need, so a key meant for one byte cannot carry 255.

**The initial list:**

| Key | `MaxValueLen` | Value |
|---|---|---|
| `vote1` | 1 | a vote, its meaning set by whoever puts the question |
| `vote2` | 1 | the same, for a second question |
| `BTC/USD` | 8 | the price of 1 BTC in USD, an IEEE 754 double (float64), big-endian |
| `PROX/USD` | 8 | the price of 1 PROX in USD, an IEEE 754 double (float64), big-endian |

Price keys follow the usual BASE/QUOTE form: `BTC/USD` is the price of one BTC in USD. Prices are 8-byte doubles rather than 4-byte floats: a float's 24-bit mantissa keeps about 7 significant digits, which may be too coarse for a price, and the 4 bytes saved per price come to 0.8 KB per branch at 100 sequencers declaring both prices. The ledger does not check that a value is a valid number; values are bytes to it.

Every node must hold the same list: a pair with a key one node accepts and another does not gives the two different commitments for the same branch. Changing the list is therefore a consensus change and ships like one, in a release every node runs before any sequencer declares under a new key (section 11, item 2).

`MaxOracleKeyLen` is 8 bytes. Keys are readable strings, so the list needs no separate name; printable ASCII also guarantees the key holds no 0x00 byte. The description is informational: the node does not check values against it.

### 2.2 The canonical rule

Given the bytes of element 4, every node computes the declared set as follows:

1. Parse element 4 as a tuple; if it does not parse, the set is empty.
2. Split each element at its first 0x00 byte into key and value; an element with no 0x00 byte is dropped.
3. Drop every pair whose key is not in the list (section 2.1), whose value is empty, or whose value is longer than the key's `MaxValueLen`. An empty key is never valid, so a pair with an empty key or value is a no-op, as specified.
4. Sort the remaining elements in ascending byte order of `key || 0x00 || value`.
5. Of the pairs sharing a key, keep only the last, the greatest in that order; identical pairs collapse into one. The relative order of what remains is unchanged.

Because no key contains 0x00, the order of step 4 is the order by key first, then by value: a key that is a prefix of another sorts first (`vote1` before `vote10`), and for one key the values are compared as byte strings, a shorter value sorting before a longer one that begins with it. Step 5 therefore keeps, for a repeated key, the greatest value. An honest sequencer writes each key once, sorted, so steps 4 and 5 change nothing; they make the result independent of what a dishonest one writes.

The result is a list of at most one pair per key, in key order. Its size is bounded by the output's own limit (8,192 bytes, `MaxOutputSize`, `ledger/limits.md`) and by the number of accepted keys.

## 3. The oracle values of a branch

### 3.1 Declarations

Let `B` be a branch and `S(B)` the non-branch sequencer transactions of `B`'s delta: those of its past cone not in its baseline's state (the set `PastCone.NumNewTransactionStats` counts as `numSeqTx`), branch transactions left out. For each sequencer ID `q` appearing in `S(B)`:

- the transactions of `q` in `S(B)` form one line of `q`'s chain (a past cone is conflict-free, so it holds one line of each chain) and are ordered by timestamp, which strictly increases along a chain;
- the **declaration** of `q` is the declared set (section 2.2) of the latest transaction of that line whose declared set is not empty, taken as a whole. Pairs in earlier transactions of the line do not count, even for keys the latest declaring transaction leaves out.

A transaction with an empty declared set is skipped, not taken as a withdrawal. That is what lets a sequencer declare once per slot (section 6): its later milestones in the slot carry nothing and leave the declaration standing. A sequencer whose line in `S(B)` declares nothing has no declaration and does not appear in the oracle values.

**Branches declare nothing.** Element 4 of a branch's sequencer output is not read. A branch is in no later branch's delta (it is the next one's baseline, or it lost its slot), so a declaration on it would only ever count in its own oracle values, beside the claims of the slot before. Leaving branches out keeps the table of the branch of slot `s` to what was declared in the history it adds, essentially slot `s − 1`.

Nothing is carried from one branch to the next. A sequencer appears in `B`'s oracle values only if one of its declaring transactions is in `B`'s delta: a sequencer that declares nothing in a slot has no values in that slot. Oracle values record what was declared in the new history, not a standing register. A sequencer's latest standing claim is in its chain output in the state, when its latest milestone declared.

The branch builder computes the same set from its own past cone before the branch exists. Since the branch declares nothing, no pre-seeding is needed.

### 3.2 Regrouping by key

The oracle values of `B` are the map key → (sequencer ID → value) built from the declarations: for every key `k` declared by at least one sequencer, the map from each such sequencer's ID to its value of `k`. Keys are ordered ascending as byte strings, and within a key the sequencer IDs ascending as 24-byte strings. Keys with no entry do not appear. Empty oracle values are the empty map.

**Colliding prefixes.** The table names sequencers by the first 8 bytes of their chain IDs (section 4). If several sequencers with a declaration share those 8 bytes, the rule for repeated keys applies to them: only the one with the greatest full chain ID is kept, and the others are left out, as if they had declared nothing. Every prefix in a table then names one sequencer.

The result depends only on the transactions of `B`'s delta and on the list of accepted keys: it is deterministic in the sense of D1 of `kb/dag_semantics.md`, and it reads nothing but the past cone, as D9 requires.

## 4. Serialization and commitment

Non-empty oracle values serialize as nested tuples in the encoding of EasyFL's `tuples` package (`TupleEditable.Bytes`, the element-length width the smallest that fits the longest element):

```
oracleValues = tuple( D, K_1, K_2, ..., K_n )                 n >= 1
D            = tuple( prefix_1, prefix_2, ..., prefix_m )        the dictionary: 8-byte prefixes of the sequencer IDs, m >= 1
K_i          = tuple( key_i, E_i1, E_i2, ..., E_ik )             keys ascending, k >= 1
E_ij         = index_ij (2 bytes) || value_ij (1..MaxValueLen)   indexes ascending
```

- **The dictionary** `D` lists, once each, the sequencers that appear in the table, that is those with a non-empty declaration, each by the first 8 bytes of its 24-byte chain ID (`base.ChainIDLength`), in ascending order of the full ID.
- **An entry** `E_ij` names its sequencer by its position in `D`, a 2-byte big-endian index from 0, followed by the value. The index has a fixed width, so the entry splits without a separator. `D` is in the order of the full IDs, so entries ordered by index are ordered by sequencer ID, as section 3.2 requires.
- **Limits.** A tuple holds at most 16,383 elements, so `D` holds at most 16,383 IDs, within the 2-byte index; a delta with more declaring sequencers is not reachable within the attachment budget, and a branch whose oracle values cannot be serialized is invalid.

Why a dictionary of prefixes: a sequencer is written once per table, in 8 bytes, and each of its entries costs 2 bytes for the reference, so the IDs no longer dominate a table of short values. With the initial list (section 2.1) and every sequencer declaring all four keys, the table is about 3.9 KB per branch at 100 sequencers (the dictionary 0.9 KB of it), about 33 MB per day at one branch per slot of about 10 s, against 11.8 KB with the full ID in every entry.

**Prefix to chain.** The table names sequencers by prefix, not by full ID. A reader maps a prefix to its chain ID through the branch's delta, or keeps a cache of prefix → chain ID, as any front end can: the set of sequencers changes slowly, so the cache is small and almost always hits. Two declaring chains sharing a prefix in one table by chance has probability about N²/2⁶⁵ per branch, negligible. When it happens, all but one of them drop out of that table (section 3.2): their values disappear for that branch, as if not declared, and the table stays deterministic and unambiguous. Doing it on purpose, to suppress another sequencer's values, means making a chain that shares its 8-byte prefix and has a greater full ID: about 2⁶⁵ hashes.

The other forms considered: the full ID in every entry (largest), a dictionary of full IDs (repeats about 2.4 KB of IDs per branch, almost all the same from one branch to the next), and an adaptive prefix from 4 bytes (smaller still, but its length varies from table to table).

The **commitment** is `blake2b-256(oracleValues)`, 32 bytes, or empty when the oracle values are empty. Empty oracle values have no serialization and are not stored.

**On the branch.** The commitment is element 5 of the stem's `DAGDeltaData` tuple (output index 3 of the stem, `ConstraintIndexChain`). That tuple is the branch's set of derived values that nodes already recompute and check in `enforceStemValues`; it is read element by element, with absent elements read as empty, precisely so that values can be appended without changing any EasyFL arity, and an empty element costs nothing. A `TxConstraints` entry was the alternative: it must evaluate to non-empty, so the empty commitment would become an absent entry, and index 0 still holds the stale bid-salt slot. The dagstore already reads `DAGDeltaData` into its branch row (schema 5).

## 5. Validation

From the activation slot `S_OV` (section 9), for a branch `B` of slot `S_OV` or later, `enforceStemValues` computes `B`'s oracle values and their commitment and compares it with element 5 of the stem's `DAGDeltaData`: the declared element must be exactly the computed commitment, 32 bytes or empty. A mismatch rejects the branch (`errStemValueMismatch`) and is logged in the computed-versus-declared block with the others. An absent element 5 reads as empty, so a branch from a builder without this release passes only when there is nothing to commit to. Before `S_OV` element 5 is not read.

The check is made where and when the `NumSeq` check is made, on the same set of transactions: it adds no case to the snapshot boundary or floor substitution (`kb/dag_semantics.md` §2.4). If the body of a transaction of `S(B)` is missing, the attacher cannot compute the value and gives no verdict, as for the shared part (`sharedPart` returning `ok = false`), rather than marking the branch bad.

The computation is one pass over `S(B)`, already enumerated for the counts, parsing one extension element per sequencer transaction; the sort is over at most the number of accepted keys times the number of sequencers in the delta.

### 5.1 Addition to `kb/dag_semantics.md`

Approved by the user and applied 2026-12-06, after the shared part in §1.7:

> **Oracle values of a branch** (from the activation slot of the node release that introduces them, `kb/oracle_values.md`): the map key → (sequencer ID → value) derived from the declarations in the sequencer outputs of the non-branch sequencer transactions of `B`'s delta, each sequencer's declaration being the declared set of its latest transaction in the delta that declares anything. It is a function of `B`'s delta and of the list of accepted keys only (D1, D9). A branch commits to it on its stem and is invalid if the commitment differs. It enters no other value: not coverage, the score, eligibility, health or the latest reliable branch.

## 6. The sequencer

**Where values come from** is sequencer policy, not consensus: the protocol only reads what ends up in element 4, and how a sequencer produces it is up to the sequencer. The reference sequencer takes its configuration from two places. Normally it is in the **sequencer data**, the JSON of element 5 of the sequencer output (`seqdata.SequencerData`). It may also come from the node's config file, under `sequencer.oracle` in the same format, for a key the sequencer data does not configure. The controller sets the sequencer data like any other sequencer parameter, by a set-params request (`proxi node sequencer set-params`, section 10, or `--json` for the whole data). Configuration in the sequencer data is read from the sequencer's own chain output, so it travels with the chain, whatever node runs it. Configuration in the config file stays on the node, and is the place for a source that needs a secret. A new key `oracle` holds one entry per oracle key, of one of two kinds:

```json
"oracle": {
  "vote1":   "0x01",
  "vote2":   {"value": "y", "until_slot": 460000},
  "BTC/USD": {"source": "https://example.org/btcusd", "max_age": 6}
}
```

- **Static: a string**, for votes and other values that change only when the controller changes them: copied as is into every declaration. A UTF-8 string, or `0x` followed by hex for raw bytes. `vote1` takes one byte (section 2.1), so `"0x01"` or `"y"`, not `"yes"`. A static value declared only up to a slot is an object with `value` and `until_slot`: it is declared in milestones of slots up to `until_slot` inclusive, and after that the entry is a no-op until the controller removes or replaces it. Without `until_slot` it is declared for as long as the entry stays.
- **From a source: an object** with `source`, for prices and other feeds: the sequencer fetches the URL in the background, every slot, and declares the response body, trimmed, read as UTF-8 text or `0x` hex as above. For a price key it reads a decimal number, such as `97000.5`, and declares it in the key's encoding, an 8-byte float64. A value whose last successful fetch is more than `max_age` slots old (default 6) is not declared, so a dead source makes the key disappear instead of repeating a stale value.

Keys not in the list, empty values and values longer than the key's maximum are left out by the sequencer, as the canonical rule would drop them anyway.

The sequencer data is part of the sequencer output, so it is in the ledger state and readable by anyone. A source URL there is public and must carry no secret, such as an API key; such a source belongs in the config file. The upside is transparency: anyone can compare what a sequencer declared with the source it names. Builds that do not know the key `oracle` keep it unchanged (`SequencerData.extra`). The configuration is carried on every milestone, and shares the output's 8,192-byte limit with element 4.

**What the builder writes: once per slot.** The first non-branch milestone of the slot carries the sequencer's full current set in element 4 (a branch declares nothing, section 3.1, so where the sequencer's first transaction of a slot is its branch, the milestone after it declares). More precisely, a non-branch milestone carries the set, already canonical (keys sorted, each once, values within limits), **unless a milestone of the same slot on its own chain line already carries one**; then element 4 is empty. The builder checks this by walking its chain predecessors back to the slot's start. In the normal case only the first milestone after the branch declares. Two cases make the sequencer declare again in the same slot, and both are needed:

- its line changed: the sequencer left a milestone that lost (for example one built on a branch that lost the slot) and continues from an earlier output, so the declaring milestone is no longer behind it;
- the values changed within the slot and the sequencer wants the new ones to count. This is optional: the latest declaring milestone in the next branch's delta is the one that counts.

A sequencer whose declaring milestone never enters the next branch's delta has no values in that slot. That is the intended behaviour: a value is declared in a slot only if the sequencer put it there and the network took it in. Keys not in the list are not written. Branches carry an empty element 4.

**The branch.** The branch builder computes the oracle values of its own past cone (section 3.1) and writes the commitment as element 5 of the stem's `DAGDeltaData`, in `SeqTxBuilder.buildStemLock`, beside the counts. The txbuilder is shared by every sequencer version, so `v2` and `v3` both get it.

## 7. The txstore

A node that attaches a branch with non-empty oracle values writes the serialization to the txstore under the 33-byte key `txid(B) || 0x4F` ('O'), from the attacher's wrap-up, through the txstore writer. Every branch attached as good gets its entry, competing branches of one slot included, each under its own ID.

- The key begins with the branch's txid, so it falls under the slot's prefix: `DeleteSlot` and the dagstore's purge of the nodes' txstore remove it with the slot, with no new code.
- Every reader iterating the txstore by prefix must skip keys that are not 32 bytes long. `BranchesInSlot` already does (`base.TransactionIDFromBytes` refuses them); the others are to be checked when this is built: the DAG explorer (`/api/slot`), `proxi db txstore`, `txstore/conewalk`, and the dagstore's branch listing for feeders.
- An entry is checked by hashing it against the branch's commitment, so it can come from anywhere.
- **Pulling.** A new type of pull request asks a peer for the oracle values of a branch by its txid; the peer answers from its txstore, or not at all when it has no entry. The receiver checks the answer against the branch's commitment and drops it on a mismatch. A node that attached a branch without computing its oracle values (in sync against a floor) pulls them in the background. **Nothing waits for a pulled answer**: attachment, sync and the sequencer never depend on it. The txstore may therefore lack the oracle values of some branches, and the API answers `404` for them.
- API: `GET /api/v1/oracle_values?branch=<txid>`, the parsed table and the raw bytes, `404` when there is none; `branch=lrb` for the latest reliable branch. `proxi node oracle [<branch txid>|lrb]` prints it.

## 8. The dagstore

The node pushes transactions to its dagstores after stage 2, before attaching them (dagstore `SPEC.md` §5.2), so a branch's oracle values do not exist yet when its bytes are pushed. They travel separately:

- **Push.** After writing the entry (section 7), the node sends `(branch txid, oracle values)` to its trusted dagstores in a new peering message on the gossip protocol, through the same bounded per-peer queue.
- **Check.** The dagstore hashes the bytes and compares them with element 5 of the branch's stem; until the branch's bytes are there the pair waits in intake. A mismatch is dropped and the feeder logged, as a wrong branch listing is.
- **Store.** One row per branch: `branch_oracle(branch, bytes)`, kept and pruned with the branch.
- **History.** The dagstore uses the same pull request as nodes (section 7) for the walk of history, for any branch whose values did not arrive by push, and for replication between dagstores (a dagstore as feeder answers from its own table). A feeder without the entry does not answer; the dagstore asks another, and a branch whose values no feeder holds stays without them.
- **Prefixes.** The dagstore resolves each dictionary prefix to its full chain ID from the branch's cone, which it holds, and stores the full ID (its `chain` dictionary), so its queries are by chain.
- **Indexing: to be decided.** The natural candidate is one row per entry, `oracle_value(branch, slot, key, sequencer, value)`, indexed on `(key, slot)` and on `(sequencer, key, slot)`, for the canonical lineage only. It answers "the values of key k over a range of slots" and "what sequencer q claimed for k".

The dagstore's spec is in its own repository (`lunfardo314/dagstore`, `SPEC.md`); this section is what its change has to cover.

## 9. Activation and release

A node release, like the shared part of the score (`kb/shared_coverage.md`): the rule applies to branches of slot `S_OV` or later, chosen when the release is built and at least a few days after it. No library upgrade and no new EasyFL symbol: the extension tuple and `DAGDeltaData` already have room, and nothing in the ledger reads either new element.

Old nodes accept a branch carrying element 5, since they ignore it. A sequencer without the release builds branches with no element 5, which new nodes refuse from `S_OV` as soon as anyone in the delta declares a value. Every sequencer must therefore run the release before `S_OV`, and no sequencer should declare a value before `S_OV`. Wallets are unaffected.

Tests: the canonical rule on hostile inputs (unsorted, repeated keys, 0x00 inside values, a key with no separator, a value one byte over its key's maximum, unknown keys, a malformed tuple); the latest declaring transaction of a chain line taken as a whole, later empty milestones skipped and earlier keys not carried; a branch's element 4 ignored; two declaring sequencers sharing an 8-byte prefix, only the one with the greater full ID kept; the builder declaring once per slot and again after its line changed; the serialization against fixed vectors, so other implementations (the dagstore, a Rust reader) can be checked; a branch with a wrong, missing or extra commitment refused after `S_OV` and accepted before; competing branches with different oracle values; the txstore entry purged with its slot and skipped by every prefix reader; core tests under `-race`.

## 10. Implementation notes

**Rename `OracleData` to `DAGDeltaData`.** The stem's tuple of derived aggregates is unrelated to oracle values, and the shared name would mislead every reader of both. Renamed with it: the type `ledger.OracleData` and `OracleDataFromBytes`, the methods `Output.OracleData` and `MustOracleData`, `txbuildercore.OracleElementsFromBytes` (to `DAGDeltaElementsFromBytes`), the printed form `oracleData(...)` and the "oracle block" of `enforceStemValues`' mismatch log, and the comments that name it (`ledger/lock_stem.go`, `ledger/output.go`, `ledger/genesis.go`, `ledger/multistate`, `ledger/txbuildercore/library_proof.go`, `core/attacher`, `core/vertex/past_cone.go`, `sequencer/txbuilder_seq`, `api`). The bytes do not change, so the rename is no consensus change and may ship before the rest. The dagstore imports these packages and takes the new names when it moves to a proxima commit carrying them; its `SPEC.md` speaks of "the stem's oracle data" and is updated to the new name there.

**The command line for oracle configuration.** `proxi node sequencer set-params` (alias `seq`) gets a separate path for oracle entries, beside the existing per-field flags and `--json`. It changes only the `oracle` key of the sequencer data, leaving every other field as it is:

```
proxi node seq set-params --set-oracle-value <key>:<value> [--until-slot <slot>]
proxi node seq set-params --remove-oracle-value <key>
```

- `--set-oracle-value` sets a static value: the key up to the first `:`, the value after it, as a UTF-8 string or `0x` followed by hex. It may be repeated in one command. Keys in the list therefore contain no `:`.
- `--until-slot` makes every value set by the command an object `{"value": ..., "until_slot": <slot>}`: declared up to that slot inclusive, a no-op after it. Without it the value is a plain string, declared until removed.
- `--remove-oracle-value` removes the entry for a key, of any kind. It may be repeated.
- `proxi` refuses a key not in the list, a value longer than the key's `MaxValueLen`, and an `--until-slot` already past; the list is compiled into `proxi`, as into the node, so no API call is needed.
- Each command is one set-params request, at its usual fee.

This covers voting: a sequencer operator votes with `--set-oracle-value vote1:0x01 --until-slot <end of the vote>`, changes the vote by setting the key again, and withdraws it with `--remove-oracle-value vote1`. Source entries are set with `--json` for now, or in the node's config file.

## 11. Open questions

Decided 2026-12-06: keys up to 8 bytes, readable strings, each with its own maximum value length (section 2.1), and the initial list; a sequencer's declaration is its latest declaring transaction's set as a whole, declared once per slot (sections 3.1, 6); oracle values pulled by their own request, never waited for (sections 7, 8); sequencers in a dictionary of 8-byte chain ID prefixes, referenced by 2-byte indexes (section 4).

1. **Size.** A pair costs at most 264 bytes in the output and 257 in the table, plus one 8-byte dictionary entry per sequencer. The list, with each key's `MaxValueLen`, bounds the table. A cap on the size of one declared set, applied in canonical order as part of the rule, is a further option once the list grows.
2. **The activation slot.** A later change of the list is a consensus change; without a slot in the list itself, it needs its own activation slot in the release that carries it, or must come with a release that every node runs before anyone declares under the new key. A sequencer declaring a new key early would otherwise split old nodes from new ones.

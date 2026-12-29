# Oracle page and its API

> **BUILT 2026-12-29 on `feat/oracle-page`, not released.** The page `/oracle`: the oracle data of one branch, keys folded, each key read in one of two ways, `generic` or `folded`. Behind it two API endpoints for drilling down, the keys of a branch and the values of one key, with the coverage consolidated per key and per value by the node, and a cache that lets many viewers read them at once. Today's page and API are legacy, not used by anyone yet: the page is replaced, the endpoint for the full table stays. API and page only: no ledger rule, no change of the oracle data, its serialization or its commitment (`oracle_data.md`). Read before touching `api/server/oracle.go` or `api/oracledata`.

## 1. Purpose, and what changes

Oracle data is meant to be watched: a vote by many people at once, over days, a price feed continuously. What a viewer needs first is consolidated: how much coverage declared a key, and, in a vote, how much coverage stands behind each value. The single declarations come after, for the one key being looked at. So the node serves the two levels separately, does the sums itself, once per branch, and answers from memory.

Since v1.9.4 a node serves `/api/v1/get_oracle_data` (the whole table of a branch in one answer) and the page `/oracle_data` built on it. Neither needs backward compatibility.

| Part | Today | After |
|---|---|---|
| Page | `/oracle_data`, a flat list of declarations per key | removed; `/oracle` with `generic` and `folded` views |
| Full table | `get_oracle_data` | kept as it is, served through the cache |
| Drill-down | none | `get_oracle_keys`, `get_oracle_values` |
| Consolidated coverage | per key only, summed in the browser | per key and per value, summed by the node |
| Prefix → sequencer ID | cached, dropped 24 h after last use | same |
| Sequencer names, coverage, the parsed table | read from the state and the txstore on every request | cached per branch |
| Latest reliable branch | looked up on every request | looked up at most once a second |

## 2. Terms

- **Coverage** of a sequencer: balance plus frozen coverage, `ledger.Coverage` of its chain output in the state of the branch shown. `get_oracle_data`, released before this page, reports the same number under the name `capital`. In motes in the API, in PROX on the page.
- **Coverage of a key**, or of a value: the sum of the coverage of the sequencers that declared it.
- **Supply**: the total supply on the branch shown, from its stem. The page gives every coverage as a percentage of it too.

The order of keys in the oracle data was fixed when the branch was built, from each sequencer's output in the branch's delta. The coverage shown is read from the branch's state and can differ slightly, for the sequencer that issued the branch in particular. Keys are therefore served and shown in the order of the table, not sorted again.

## 3. API

The two new endpoints are GET and choose the branch as `get_oracle_data` does, with the same code: `branch=<hex txid>`, or the latest reliable branch without it; `back=1` takes the previous branch on its lineage.

### 3.1 Keys of a branch

`/api/v1/get_oracle_keys[?branch=<hex txid>][&back=1]`

```json
{
  "branch_id": "00094e58...",
  "slot": 609880,
  "committed": true,
  "supply": "140000000000000",
  "keys": [
    {"key": "vote1", "num_sequencers": 12, "coverage": "48210339000000"},
    {"key": "pxbtc", "num_sequencers": 3, "coverage": "9120000000000"}
  ]
}
```

### 3.2 Values of one key

`/api/v1/get_oracle_values?key=<key>[&branch=<hex txid>][&back=1]`

```json
{
  "branch_id": "00094e58...",
  "slot": 609880,
  "committed": true,
  "supply": "140000000000000",
  "key": "vote1",
  "num_sequencers": 12,
  "coverage": "48210339000000",
  "by_value": [
    {"value": "01", "num_sequencers": 9, "coverage": "39100339000000"},
    {"value": "00", "num_sequencers": 3, "coverage": "9110000000000"}
  ],
  "values": [
    ["<sequencer ID, hex>", "<sequencer name>", "<value, hex>", "<coverage, motes>"],
    ["3f0a...", "hboot", "01", "11500000000000"]
  ]
}
```

- `by_value` is the consolidation: one element per distinct value, by coverage descending, then by value bytes. For a vote this is the tally, and a program following one needs nothing else. Its numbers add up to `num_sequencers` and `coverage` of the key.
- Values are the same when their bytes are the same: `1` as text (`31`) and `1` as a byte (`01`) are two values.
- `values` is the array of arrays, four strings per sequencer in this fixed order, by coverage descending, then by sequencer ID.
- The arrays sit in an object so that the answer names its branch, which the caller does not know when it asks for the latest reliable one, and so that errors keep the API's usual form.
- Hex is without `0x`, for IDs and values alike, unlike the values of `get_oracle_data`.
- Coverage and supply are decimal strings, in motes.
- A key may hold any printable ASCII character, `&`, `#`, `%` and `+` included, so the caller must URL-encode it.

### 3.3 Cases without data

| Case | Answer |
|---|---|
| The branch carries no commitment | `committed: false`, empty list |
| The branch commits to empty oracle data | `committed: true`, empty list |
| The key is not in the branch | `committed: true`, empty `by_value` and `values` |
| `key` missing or not a valid key (`oracle.ValidKey`) | error |
| Branch unknown to the node | error |
| Committed, but the node does not hold the data, or its copy does not match the commitment | error, "not available on this node" |
| A sequencer's prefix does not resolve to one sequencer | its row is served with the 8-byte prefix as ID, empty name and empty coverage, counted as 0 in sums |

Empty lists are `[]`, never `null` or absent.

### 3.4 The full table

`/api/v1/get_oracle_data` keeps its parameters and its answer, for whoever wants a whole branch in one call. It is served from the same cache.

## 4. The cache

One type in `api/server/oracle.go`, through which all three endpoints read. The aim: however many viewers there are, a branch is read from the databases once, and requests do not reach the locks the attachers and the sequencer use.

**Prefix → full sequencer ID.** Today's `prefixCache`: filled from the branch's state when an unknown prefix arrives, an entry dropped 24 hours after its last use. It outlives branches because sequencers rarely change.

**Branch → resolved oracle data.** Key: the branch ID. Entry, built once:

- the slot, the supply and whether the branch commits;
- the sequencers, each with its full ID, name and coverage: the relation (branch, sequencer ID, name, coverage);
- the finished answers of all three endpoints: the full table, the keys in its order with their number of sequencers and coverage, and per key its values consolidated and its declarations sorted. A request only serializes one of them.

The serialized table is at most 32 KiB, so an entry is small.

**The latest reliable branch**, kept for one second. Finding it takes the lock of the branches module, which the attachers use, and may commit a pending branch to the state, so it must not run once per viewer. A slot lasts about 10 seconds; one second of delay is not visible.

Rules:

- **No invalidation.** A branch, its state and its oracle data never change, so a branch entry can only be dropped, never go stale.
- **Dropped** when unused for 10 minutes, at the next branch loaded, and at most 64 branches are kept, the least recently used going first. In normal use a few entries are live; the cap is for callers walking old branches.
- **One load per branch.** When a new branch becomes the reliable one, all viewers ask for it at about the same time. The first request builds the entry, the others wait for it. The lock of the cache is not held while building, so requests for other branches are not delayed.
- **Failures are not kept.** A failed read, or data missing now, may be there for the next request. Requests that waited get the same error, the next one tries again. A prefix that matches no sequencer, or several, is a result and is kept with the entry.
- `back=1` together with an explicit `branch` looks that branch up on each request, to find the one before it. The page does not ask this way.
- Entries are shared between requests, so they are read-only once built.

**Data still in the write queue.** Oracle data is written to the txstore in batches, up to half a second after its branch is attached, longer on a busy disk, and the branch can be the latest reliable one before that. The txstore writer therefore keeps queued oracle data readable until it is written, as it does transaction bytes, and `Workflow.GetOracleData` looks there first. Without it every viewer would get "not available" for a moment after each branch: a load test on a live node showed it.

**Caching outside the node.** A successful answer to a request with an explicit `branch` never changes, so it carries `Cache-Control: public, max-age=3600`, and a browser, or a proxy in front of a public node, need not ask again. All other answers, errors included, carry `no-store`.

## 5. The page

`/oracle`, one HTML file with no external dependencies, in the style of today's page, which it replaces.

**Top.** The branch shown: ID, slot, number of keys. The choice of branch: the latest reliable one (default), the one before it, or a branch ID typed in; `/oracle?branch=<hex txid>` opens a given branch directly. Refresh every 10 seconds, on by default, not offered for a fixed branch.

**First level, keys.** One folded row per key: name, number of sequencers, total coverage and its share of the supply. Loaded with one call of `get_oracle_keys`.

**Unfolding a key** loads its values with `get_oracle_values`, always with the `branch_id` the key list came with, so the two never show different branches. The unfolded key has a switch between the two interpretations. The switch is per key, since a vote and a price are read differently; `generic` is the default.

**`generic`.** One row per sequencer, by coverage:

| name | sequencer ID | coverage | % of supply | ASCII | hex | integer | float |
|---|---|---|---|---|---|---|---|

**`folded`.** One more level:

1. one folded row per distinct value, from `by_value`: the value in the same four forms, number of sequencers, consolidated coverage and its share of the supply;
2. unfolded, the sequencers that declared it: name, sequencer ID, coverage, share of the supply; by coverage descending.

Every percentage on the page, of a key, a value or a sequencer, is of the total supply on the branch, to two decimals (`<0.01%` for less). So the share of a key is the turnout of a vote, and the shares of its values add up to it, not to 100%. Coverage is rounded to 1 PROX. Both interpretations come from the same answer, so switching makes no request.

**Decoding**, done in the page:

| Form | Rule | Otherwise |
|---|---|---|
| ASCII | every byte is printable, 0x20 to 0x7E | `-` |
| hex | always | |
| integer | 1 to 8 bytes, unsigned, big-endian | `-` |
| float | exactly 4 or 8 bytes, IEEE 754, big-endian, finite | `-` |

The node does not know what a key means, so several forms can be filled at once and only one is what the operator meant: the text `0.51` is also a 4-byte integer and a 4-byte float. A decimal number written as text appears under ASCII only as itself; the integer and float columns read raw bytes and do not parse text.

**Behaviour.**

- A refresh keeps what is unfolded, at both levels, and each key's interpretation. When the branch has not changed, nothing is reloaded.
- An answer that arrives after the branch shown has changed is discarded.
- An empty branch says which case it is: no commitment, or no sequencer declared anything. This is ordinary, not an error: on 2026-12-29 three reliable branches checked (slots 609878, 609880 and 609882) all committed to empty oracle data.
- Sequencer names, keys and values are written by strangers: everything is escaped before it enters the page.
- Sequencer IDs are shortened, the full ID shown on hover and copied on click.

## 6. Where it is built

- `api/api.go`: `PathGetOracleKeys`, `PathGetOracleValues` and the two answer types; `PathOracleData` becomes `PathOracle`, `/oracle`.
- `api/server/oracle.go`: the cache; the branch choice taken out of `getOracleData` into a function shared by the three endpoints; `oracleDataOf` becomes `oracleAnswersOf`, building a cache entry, with the consolidation in `newOracleAnswers`; the two handlers.
- `api/server/server.go`: two handlers registered.
- `core/core_modules/txstore_writer`, `core/workflow/access.go`: queued oracle data readable (section 4).
- `api/oracledata`: the page rewritten under the new path.
- Documents: `oracle_data.md` sections 7 and 10 (the API, the page, the prefix cache), pointing here; `api/api.md`, which lists no oracle endpoint today; `participate/run_sequencer.md` on the docs site, which names the old page, at the release that carries this.

No node configuration: the endpoints are on wherever the API is.

## 7. Tests

`api/server/oracle_answers_test.go`:

- the three endpoints on a real state: totals, order, a sequencer which does not resolve, a key holding `&`, `%` and `+`, the cases of section 3.3, the cache headers, "not available" followed by the data, and how often the state, the txstore and the latest reliable branch are read;
- the consolidation of several sequencers on the same and on different values, adding up to the key;
- the cache under `-race`: one load for concurrent requests, a failed or panicking load released and not kept, the cap and the expiry.

`TestPendingOracleData` of the txstore writer: oracle data readable while queued, while being written, and from the store after that.

Checked by hand on 2026-12-29 on a standalone node whose sequencer declared a text, a float and a decimal text: the endpoints agree with `get_oracle_data`, and 20 clients polling without pause for half a minute, over two branch changes, got about 6,300 answers a second (median 3 ms) and no error, with the branches committed on time. The script of the page was run in a JavaScript engine against stubbed answers (unfolding, both interpretations, refresh, late and failed answers, escaping), not yet in a browser.

# Architecture and orientation

The developer's front door to this repository: what the system is made of, how
the pieces relate, and where everything is documented.

Three landing pages, one each for a different reader:

| Document | Reader | Organised around |
|----------|--------|------------------|
| [`README.md`](README.md) | Someone deciding whether Proxima is interesting | What it claims and why |
| **`ARCHITECTURE.md`** (this file) | A developer about to change something | The system |
| [`CLAUDE.md`](CLAUDE.md) | Claude Code | Working rules and conventions |

Concepts — what a tangle is, why coverage decides consensus, what a sequencer is
for — are on the [docs site](https://lunfardo314.github.io/#/overview/1-what-proxima-is)
and in the [whitepaper](https://arxiv.org/abs/2411.16456). This file assumes
them and describes the *implementation*.

Roughly 80,000 lines of Go, plus 42,000 of tests.

---

## 1. The shape of the system

A Proxima node does four things, and each is a layer:

```
   ┌──────────────────────────────────────────────────────────┐
   │  ledger/          THE RULES                              │
   │  What a valid transaction is. EasyFL constraints, the    │
   │  UTXO model, ledger time, the committed state (trie).    │
   │  Identical on every node — changing it is a hardfork.    │
   └──────────────────────────────────────────────────────────┘
                              ▲
   ┌──────────────────────────────────────────────────────────┐
   │  core/            THE DAG                                │
   │  Turns arriving bytes into a validated in-memory DAG,    │
   │  and at slot boundaries into committed ledger states.    │
   │  Node-local: a cache and a pipeline, not protocol.       │
   └──────────────────────────────────────────────────────────┘
          ▲                                        ▲
   ┌──────────────┐                        ┌───────────────────┐
   │ peering/     │                        │ sequencer/        │
   │ TRANSPORT    │                        │ ISSUANCE          │
   │ libp2p       │                        │ Optional. Decides │
   │ gossip+pull  │                        │ what this node    │
   │ One message  │                        │ puts on the       │
   │ type: a raw  │                        │ network           │
   │ transaction  │                        │                   │
   └──────────────┘                        └───────────────────┘
          ▲                                        ▲
   ┌──────────────────────────────────────────────────────────┐
   │  api/ + proxi/    ACCESS                                 │
   │  REST and WebSocket surface; the CLI wallet, which is    │
   │  modelled as an external wasm wallet and does not share  │
   │  the node's in-process ledger singleton.                 │
   └──────────────────────────────────────────────────────────┘

   node/ owns the lifecycle; global/ carries logging, metrics, context,
   shutdown; util/ is leaf utilities with no Proxima semantics.
```

The division that matters most: **`ledger/` is protocol, `core/` is not.** A
disagreement about `ledger/` splits the network. A disagreement about `core/` is
a local performance or liveness problem. Almost every "is this a hardfork?"
question resolves by asking which side of that line the change falls on.

The second division: **`sequencer/` is optional.** An access node is a full node
— it validates every transaction and holds a valid ledger state — but issues
nothing. A sequencer node is an access node plus the issuance add-on.

## 2. Package map

### `ledger/` — the rules (21 K lines)

| Package | What it is |
|---------|------------|
| `ledger` | The library: locks, constraints, storage deposit, inflation, genesis, the library singleton and its versioned upgrades |
| `ledger/base` | Base types with no dependencies: `TransactionID` (32 B), `OutputID` (33 B), `LedgerTime`, `ChainID`, genesis definitions |
| `ledger/def` | **The constraint layer itself**: `.easyfl` sources and the JSON constant/function definitions compiled into the library. This is where protocol rules are written |
| `ledger/transaction` | The transaction type, parsing (stage 1), the transaction context, validation (stages 2 and 3) |
| `ledger/txbuildercore` | Singleton-free transaction building and parsing. Shared by the node, `proxi` and the wasm wallet |
| `ledger/multistate` | Committed ledger states as overlapping Merkle tries over BadgerDB; branches, roots, snapshots, UTXO indexing |
| `ledger/oracle` | Oracle data: the key/value pairs sequencers declare, ranked by declaring capital, cut to a size bound and serialized deterministically per branch |
| `ledger/utxodb` | In-memory ledger state that mimics `multistate`, for unit tests |
| `ledger/tests` | Tests for the ledger and the constraint library |

### `core/` — the DAG (14 K lines)

| Package | What it is |
|---------|------------|
| `core/vertex` | In-memory representations: `WrappedTx`, `Vertex`, `VirtualTx`, the past cone and its status flags |
| `core/memdag` | The in-memory DAG — a cache of the currently relevant part of the tangle. Not a mempool |
| `core/attacher` | Solidification, conflict detection and full validation. One goroutine per sequencer transaction |
| `core/workflow` | The engine: wires the modules together, owns the node-facing entry points |
| `core/core_modules` | The long-running processes (below) |
| `core/txmetadata` | Non-persistent data riding alongside a raw transaction for consistency checks in transit |

`core_modules`: `txinput_queue` (reception, dedup, rate control, gossip),
`txsolicit_queue` (the fast lane for solicited transactions), `pull_tx_server`
(answering peers' pulls), `txstore_writer` (write-behind persistence),
`branches` (branch commit lifecycle and the committed-state index), `tippool`,
`forward_sync`, `snapshot` and `snapshot_restore`, `poker`, `events`,
`txlogger`.

### `sequencer/` — issuance (7 K lines)

| Package | What it is |
|---------|------------|
| `sequencer` | Shared config and the version registry: the operator picks a sequencer version by name in `sequencer.version` |
| `sequencer/v3` | The sequencer: strategy, slot loop, submission decisions, self-throttling; the coverage-adjustment stage 1 strategy (`kb/sequencer_search.md`) ranking by the adjusted coverage from slot 138000 (`kb/coverage_adjustment.md`); the default from v1.4.0 and, since `v2` was removed with library upgrade 7, the only version |
| `sequencer/v3/task` | Per-target-timestamp proposal building; the proposer variants (base, bootstrap) |
| `sequencer/backlog` | Tag-along outputs waiting to be consumed — the closest thing to a mempool in the system. Shared by every version |
| `sequencer/mine` | The canonical winner rule for competing mine transits: their order, the registry of received transits, the endorsement refusal of a deviating inclusion. Shared by every version |
| `sequencer/delegationpool` | Delegations tracked for freezing. Shared by every version |
| `sequencer/oracle` | The oracle values a sequencer declares: which keys, and the value of each. Shared by every version |
| `sequencer/v3/factory` | Milestone factory and own-milestone bookkeeping |
| `sequencer/txbuilder_seq` | Sequencer-side transaction construction |
| `sequencer/seqdata` | Sequencer chain data helpers |

### The rest

| Package | Lines | What it is |
|---------|-------|------------|
| `peering` | 2 K | libp2p host, Kademlia discovery, gossip and pull protocols, the connectivity map |
| `api` | 8 K | `server` (REST), `client`, `streaming` (WebSocket), `dagviz` and `dag_explorer` (DAG visualisation), `chain_explorer`, `monitor`, `holders`, `oracledata` |
| `proxi` | 17 K | The CLI wallet and node tool. Deliberately built as an **external wasm wallet** — see [§7](#7-proxi-is-not-part-of-the-node) |
| `consolidator` | 1.5 K | The wallet consolidator engine: sweeps a wallet's scattered outputs into delegations or to a sequencer, and tidies the delegation set. Optional, run by `proxi node consolidate`; any key-holding process could embed it, since configuration and output writer come in the start call and the node through an API client. `proxi node mine` does not run it: it places each reward itself, sharing only `Config` and `SelectDelegationTarget`. Spec `kb/consolidate.md` |
| `node` | 1 K | Lifecycle: databases, startup order, API server, shutdown, pprof |
| `global` | 1 K | Logging, metrics, counters, context and shutdown, sync-target state, memory watchdog |
| `txstore` | — | Raw transaction persistence |
| `txlogger` | 0.5 K | Per-transaction event log for post-hoc analysis |
| `util` | 3 K | Leaf utilities: sets, queues, keystore, byte pools, lines, semaphores. No Proxima semantics |
| `tests` | 1 K | In-process multi-node tests, plus Docker network setups |
| `examples` | — | `chess_poc`: the in-tree reference for the typed builder and the singleton |

## 3. The transaction and the UTXO

Proxima uses an advanced UTXO model. The authoritative treatment is the
[transaction model](https://lunfardo314.github.io/#/txdocs/intro) on the docs
site; what follows is what a developer needs in hand.

**One signature per transaction**, in `TxSignatureData`. This is a design
choice, not a limitation, and three things depend on it:

- The single signature uniquely identifies the **holder**, and every consumed
  input must be unlockable by that holder.
- Spam prevention needs unambiguous sender identity: `txinput_queue` rate-limits
  per holder ID.
- Tag-along commands to a sequencer rely on knowing who sent them.

Multi-signature (m-of-n) is deliberately absent at the protocol level. It can
still be expressed by a transaction through the programmability features.

### Key data structures

| Type | Size | Layout |
|------|------|--------|
| **Ledger time** (timestamp) | 5 B | 4 bytes of slot + 1 byte, of which 7 bits are ticks within the slot and the last bit is the sequencer flag |
| **TransactionID** | 32 B | 5-byte timestamp + 1 byte giving the number of produced UTXOs + the last 26 bytes of the blake2b hash of the transaction essence |
| **OutputID** | 33 B | TransactionID + 1-byte output index |

Because the timestamp is *inside* the transaction ID, ledger time and
branch-ness are readable from the ID alone, with no lookup.

### The UTXO tuple layout

A UTXO is a tuple of byte slices. The first four positions are framework slots;
positions 4+ are freeform per-lock extras.

| Index | Content | Notes |
|-------|---------|-------|
| 0 | amounts vector | token balance, inflation, frozen coverage |
| 1 | index-value tuple | controller / target / sender hashes used for trie indexing, iterated by the indexer. Each non-empty element produces one trie entry under `TriePartitionControllers`; empty entries are skipped |
| 2 | lock bytecode | EasyFL bytecode validating the unlock policy. For sig / chain / tag this is a per-kind constant (a 0-arg public symbol such as `sigLock`); `delegate` carries two policy args; `stem` carries the nine stem aggregates |
| 3 | chain constraint | optional; present iff the output is a chain output |
| 4.. | extras | per-lock state — `delegateLockState` at 4 for delegations, the sequencer constraint at 4 plus milestone data at 5 for sequencer outputs |

Design rationale and migration history are in
[`ledger/multistate/utxo_indexing.md`](ledger/multistate/utxo_indexing.md).

### Vocabulary

Terms used throughout the code and these documents, several of which are
synonyms that trip up newcomers:

- The **tangle** is the DAG of all transactions. The **memDAG** is the
  in-memory cache of the currently relevant part of it.
- **Solidification** and **attachment** are the same thing: ensuring a
  transaction's past cone is known to the node.
- A **sequencer transaction** is one issued by a sequencer. A **branch
  transaction** is a sequencer transaction whose timestamp lands on a slot
  boundary (ticks == 0); it commits a ledger state.
- **UTXO** and **output** are used interchangeably. Each one is a tuple of
  constraints expressed in EasyFL.
- The **txstore** holds every raw transaction the node has accepted.

### Entry points

- `main.go` — the node. Creates `ProximaNode` via `node.New()`.
- `proxi/` — the CLI: `init`, `db`, `node`, `wallet`, `snapshot`, `util`.

## 4. Two lifecycles

### A transaction

1. **Reception** — raw bytes arrive in `txinput_queue` from a peer or the API.
   Deduplicated, parsed (stage 1), sender identified and rate-limited, signature
   checked (stage 2).
2. **Persist and relay** — written to the txstore and gossiped onward, *before*
   the node decides whether it has capacity to attach it.
3. **Attachment** — into the memDAG; the past cone (inputs and endorsements) is
   solidified, pulling what is missing from peers. Sequencer transactions get
   their own attacher goroutine and a deterministic baseline branch, which
   defines the UTXO set they are validated against.
4. **Conflict detection** — the attacher checks that no output is spent twice
   anywhere in the past cone.
5. **Validation** — all UTXO constraints evaluated in full context (stage 3).
6. **Commit** — a branch transaction's ledger state is persisted through
   `ledger/multistate`.

Every point along that path where a transaction can be rejected, deferred,
dropped or slowed is in [`core/resilience.md`](core/resilience.md).

### A node

`main.go` → `node.New()` → `Start()`, in this order:

1. `startMetrics` — Prometheus registry
2. `checkAndRestoreOnStartup` — if the database is missing or corrupt, restore
   from the newest snapshot in `snapshot.directory`; refuse to start if there is
   none
3. `initMultiStateLedger` — open the state DB, initialise the ledger library
   from the genesis record and walk the upgrade chain
4. `initTxStore`, `initTxLogger`
5. `initPeering`
6. `startWorkflow` — the core modules
7. `startSequencer` — only if configured
8. `startAPIServer`, then optionally pprof and the memDAG debug API

Shutdown is graceful and ordered: work processes stop, then databases close.
`SIGINT`/`SIGTERM` are treated as intentional and do not write a crash log.

## 5. State: three databases

| Database | Holds | Package |
|----------|-------|---------|
| **multistate** | Committed ledger states as overlapping Merkle tries, one root per branch, plus the branch index | `ledger/multistate` |
| **txstore** | Raw transaction bytes, append-only, and each branch's oracle data beside it | `txstore` |
| **txlogger** | Per-transaction event traces, for analysis | `txlogger` |

All three are BadgerDB. The txstore is append-only and a snapshot restore does
*not* touch it, so a restored node has state without the history behind it —
missing transactions were never received and are not back-filled.

The multistate is the only one that is protocol-relevant. The memDAG is a cache
in front of it and must never be load-bearing: anything derived from the
protocol — coverage, conflict status, mutations — must not depend on what the
cache happens to still hold.

## 6. Where the rules live, and how they change

Protocol rules are written in **EasyFL**, a non-Turing-complete functional
language of formulas, in `ledger/def/*.easyfl` plus the definitions in
`ledger/def/*.json`. EasyFL is also the serialisation format: a UTXO *is* a
tuple of byte slices, and its constraints are bytecode in that tuple.

The working rule is **enforce in EasyFL when possible**. Reach for embedded Go
only where EasyFL genuinely cannot do the job efficiently: aggregation across
arbitrary positions in many outputs, arithmetic needing Go-level overflow
handling, per-transaction context caching, or crypto primitives. And the
constraint layer is authoritative: **constraints enforce, transaction builders
follow.** A duplicate assertion in Go is not defence in depth, it is a second
place to get it wrong.

Three consequences worth internalising before touching `ledger/`:

- **Renaming any EasyFL symbol is a hardfork.** Symbol names are hashed into the
  library hash. Source text and comments are not.
- **The library hash gates peering.** It is embedded in the libp2p protocol
  name, so nodes on different ledger versions cannot connect at all — a clean
  partition rather than a stream of mutual validation failures.
- **Upgrades are a chain**, walked at startup and checked against what the
  release builds from the base EasyFL library. `ledger.Upgrades` keeps every
  upgrade, and the genesis of a new ledger folds all of them, so it starts
  with the current definitions; the transaction version counts the folded
  upgrades, so a rule keyed on it holds from genesis. A pending upgrade, which no state commits
  to before its slot, may still be amended, moved or cancelled by a later release,
  as a last resort. See [`ledger/upgrade.md`](ledger/upgrade.md).

**A lock that someone other than the owner can spend must pin what it produces
in full.** That holds for an open lock (`mineLock`, `stemLock`) and for the
conditional arm of an owned one (the target path of `delegateLock`): the number
of outputs, the successor's number of constraints, and every element the lock
does not compute itself, byte for byte. An element left free lets the spender
add a constraint that runs on every later spender, and no upgrade can remove it
from an output already committed. Until library upgrade 5 a miner could halt
the mine chain this way, or keep it for one key
([`kb/library_upgrade5.md`](kb/library_upgrade5.md)). The patterns to copy are
`_targetPreservesTheRest` in `delegateLock` and the four-element `stemLock`.

## 7. `proxi` is not part of the node

`proxi` is modelled as an **external wasm wallet**. It does not use the
in-process `ledger.L()` singleton to build or display transactions; it fetches
what it needs over the API and holds it in per-process wallet state
(`glb.GetLedgerConstants()`, `glb.GetTxLibrary()`, `client.Eval`).

This is a deliberate architectural constraint, not a style preference: it is
what keeps a browser or mobile wallet possible. The rule for any new `proxi`
command is **never reach for `ledger.L()`**. The exceptions — `db_cmd`,
`chess_cmd`, `snapshot_cmd/check.go`, `util_cmd/inflation.go` — are listed in
CLAUDE.md with the reason each is exempt.

---

# Reference index

## Hard constraints — read before touching the core

These two are binding, not background. Where a change appears to require
contradicting one, that is a signal to stop and raise it.

| Document | Binds |
|----------|-------|
| [`kb/dag_semantics.md`](kb/dag_semantics.md) | The semantic model of the tangle and the memDAG. `core/memdag`, `core/attacher`, `core/vertex`, and all attachment, coverage and pruning logic |
| [`kb/sync_semantics.md`](kb/sync_semantics.md) | How a node catches up. `core/core_modules/forward_sync`, `core/attacher`, `core/workflow`, `sequencer`, `node` |

Both are evolved only with explicit approval from the maintainer.

## Developer documentation

A developer document lives in the package it documents. There is no `docs/`
directory.

**Cross-cutting**

| Document | When to read it |
|----------|-----------------|
| [`core/resilience.md`](core/resilience.md) | Before changing anything that rejects, drops, defers or rate-limits a transaction. Also when a node is shedding load and you need to know which gate is doing it |
| [`ledger/limits.md`](ledger/limits.md) | Any question of the form "how big / how many can this be" |

**Ledger**

| Document | When to read it |
|----------|-----------------|
| [`ledger/def/easyfl.md`](ledger/def/easyfl.md) | Writing or reading a constraint. Covers what is Proxima-specific; the language itself is on the docs site |
| [`ledger/upgrade.md`](ledger/upgrade.md) | Changing the constraint library or its constants |
| [`ledger/multistate/utxo_indexing.md`](ledger/multistate/utxo_indexing.md) | Adding an indexed lookup, or touching the UTXO tuple layout |
| [`ledger/multistate/snapshot_format.md`](ledger/multistate/snapshot_format.md) | Anything reading or writing snapshots |
| [`ledger/txbuildercore/wasm/README.md`](ledger/txbuildercore/wasm/README.md) | Building the wasm wallet target |

**Core**

| Document | When to read it |
|----------|-----------------|
| [`core/README.md`](core/README.md) | First stop in `core`. Package roles, the transaction path, and the traps |
| [`core/memdag/README.md`](core/memdag/README.md) | Working on the in-memory DAG |
| [`core/attacher/README.md`](core/attacher/README.md) | Attachment internals. **Opens "TODO needs review"** — treat it as notes, not as authority; `dag_semantics.md` is the authority |
| [`core/core_modules/forward_sync/sync.md`](core/core_modules/forward_sync/sync.md) | Before changing sync. It deliberately does *not* describe how forward sync works — it points at what does and lists the traps |
| [`core/core_modules/snapshot_restore/snapshot_restore.md`](core/core_modules/snapshot_restore/snapshot_restore.md) | Restore-on-startup and periodic state cleanup |

**Everything else**

| Document | When to read it |
|----------|-----------------|
| [`sequencer/README.md`](sequencer/README.md) | Working on issuance: what a sequencer does, how the reference one is built, and the versions (selection, developing a new one) |
| `sequencer/v3/README.md` | What is particular to the version, the stage 1 strategy it inherited from the removed `v2` included |
| [`sequencer/txbuilder_seq/commands.md`](sequencer/txbuilder_seq/commands.md) | Sending a sequencer a command or adding one: the tag-along lock (known sender, accept/reclaim/cleanup windows), the request payload, each request code |
| [`peering/README.md`](peering/README.md) | Working on the P2P layer |
| [`peering/network_connectivity.md`](peering/network_connectivity.md) | The connectivity-gossip protocol and the connectivity map |
| [`api/api.md`](api/api.md) | The node API `/api/v1` and the WebSocket surface |
| [`api/txapi.md`](api/txapi.md) | `/txapi/v1` — transaction building and parsing for wallets |
| [`api/logo/logo.md`](api/logo/logo.md) | The logo: the six variants, and putting one on a page |
| [`global/logging.md`](global/logging.md) | Logging configuration, levels and trace tags |
| [`txlogger/README.md`](txlogger/README.md) | The per-transaction event log |
| [`tests/README.md`](tests/README.md) | Running the in-process node tests and the Docker networks |
| [`tests/docker/docker-network.md`](tests/docker/docker-network.md) | A small testnet in Docker |
| [`examples/chess_poc/chess_poc.md`](examples/chess_poc/chess_poc.md) | The reference for the typed builder and singleton usage |

## The docs site

Public and user-facing, at <https://lunfardo314.github.io>, published from
`main` of `github.com/lunfardo314/lunfardo314.github.io`.

| Section | What it holds |
|---------|---------------|
| `overview/` | Concepts. A four-page ordered spine — what Proxima is, tokens and supply, taking part, how transactions work — with reference pages behind it on the UTXO ledger, consensus, safety and liveness, delegation and permissionlessness |
| `txdocs/` | The transaction model in technical detail: the tuple format, validation, chains, native tokens, redeemer scripts |
| `ledgerdocs/` | The EasyFL library reference: constraints, chains, locks |
| `multistate/` | Multi-ledger state and the trie |
| `participate/` | The operational guides — running standalone, access and sequencer nodes, node and wallet config, `proxi`, delegation, mining, joining the testnet |

Repository links point at these URLs; the guides do not live in this repo.

## The knowledge base — `kb/`

Design notes, plans, findings and session reports, maintained as an
incrementally-improved record. **Every document opens with a status
blockquote** — `HARD CONSTRAINT`, `LIVE`, `RESEARCH` or `META` — and that line
is more trustworthy than the document's own prose.

The working set is eight documents describing what is *running*, indexed with a
one-line description each in [`CLAUDE.md`](CLAUDE.md#kb-index): the two hard
constraints, inflation, the wallet-compaction spec, the mine chain's VRF proof
of work, the canonical winner among competing mine transits (with the pace-1
plan for the next reset), the wallet consolidator (package `consolidator`, run by `proxi node consolidate`, optional for a miner since `proxi node mine` places its rewards itself) and
the sequencer rating behind its target choice. One more,
[`kb/delegation_topup.md`](kb/delegation_topup.md), is a take 1 spec, built for
the next network reset (a hardfork): the top-up request that adds tokens to a
delegation through its target. The take 1 branch was folded into `develop` on
2026-10-08 and deleted.
[`kb/external_nonce_seeker.md`](kb/external_nonce_seeker.md) is the protocol
by which `proxi node mine` hands its nonce search to external seekers over
HTTP, with the Rust reference seeker in `proxi/node_cmd/mine/nonce_seeker/`;
read it before touching the miner's search loop or writing a seeker. A seeker
is the recommended way to mine faster: keep `proxi node mine`, which places
every reward in consensus, and replace only the search.
[`kb/library_proof.md`](kb/library_proof.md) and
[`kb/api_witnesses.md`](kb/api_witnesses.md) are the pair that lets a wallet
trust the library it compiles with over plain HTTP: the node returns a Merkle
proof that a branch's baseline state commits to the library, and the wallet
confirms that branch's ID against the witness nodes listed in its profile.
Read them before touching library loading in the API client or `proxi/glb`.
Each live library upgrade has its spec, from
[`kb/library_upgrade1.md`](kb/library_upgrade1.md) to the latest,
[`kb/library_upgrade7.md`](kb/library_upgrade7.md) (the sequencer-chosen branch
bonus, the sequencer bounds and the quiet end of the slot, active since slot
283000); read the latest before touching the branch bonus, the tie-break, the
sequencer bounds or the sequencer's timing at the end of the slot.
Library upgrade 8, [`kb/burn_frozen.md`](kb/burn_frozen.md), burned the funds
frozen after the 2026-11-17 exploit at slot 357000. The next,
[`kb/library_upgrade9.md`](kb/library_upgrade9.md) (the branch lottery: an
eligibility gate, a fixed bonus on top of chain inflation and a capital-weighted
lottery among eligible branches), is a spec out for feedback, not built.
[`kb/seq_key_rotation.md`](kb/seq_key_rotation.md) specifies key rotation for
chain accounts (every chain output locked to its own SLIP-0010 key, `rootLock`),
for a library upgrade after 9; not built.
[`kb/oracle_data.md`](kb/oracle_data.md) specifies oracle data, a node release
with no activation slot: sequencers declare key/value pairs (votes, for now) in
their outputs, every branch may commit on its stem to the table its delta
yields, and nodes keep the table beside the branch in the txstore.
[`kb/oracle_page.md`](kb/oracle_page.md) covers how it is read: the `/oracle`
page, the endpoints for drilling down by key and by value, and their cache.

[`kb/research/`](kb/research/README.md) holds six documents that were
investigated and **not built** — tick duration, branch fork convergence, credit
tokens, forced delegation, paged state scan, and delegation scalability (whose
freeze grid shipped, but whose load model is measured against nothing). They are kept apart from the live
set on purpose: a design note sitting beside live documents gets read as a
description of how things work. In that directory the assumption is inverted — if it is there, the
code does not do it.

`kb/archive/` holds 96 documents that no longer describe current work, in
three buckets, each with a `README.md` indexing every file:

| Bucket | Holds | Read it for |
|--------|-------|-------------|
| `archive/incidents/` | One event, one date, resolved | Whether a symptom has been seen before. Its index also lists issues recorded and never closed |
| `archive/shipped/` | Specs for features now on `develop`. **The code is the truth** | Why an alternative was rejected — the one thing code cannot record |
| `archive/superseded/` | Overtaken, shelved, or never taken up. **Nothing here is a plan** | Why an approach was *not* taken |

## External

| Resource | What it is |
|----------|------------|
| [Whitepaper](https://arxiv.org/abs/2411.16456) | The cooperative consensus concept in full |
| [`lunfardo314/easyfl`](https://github.com/lunfardo314/easyfl) | The constraint language and its serialisation format |
| [`lunfardo314/unitrie`](https://github.com/lunfardo314/unitrie) | The trie and Merkle structures under `multistate` |
| [`lunfardo314/dagstore`](https://github.com/lunfardo314/dagstore) | Long-term storage of the tangle history, a special node fed by the network; its design is `SPEC.md` there (design only, nothing built). Read it before changing the txstore, the peering roles or anything that deletes a node's transactions |
| libp2p, BadgerDB, cobra/viper | Networking, storage, CLI and configuration |

---

# Reading paths

Rather than reading top to bottom, start from what you are about to do.

| I want to… | Read, in order |
|------------|----------------|
| **Change a validity rule** | `ledger/def/easyfl.md` → the `.easyfl` source → `ledger/upgrade.md`. Assume hardfork; ask whether backward compatibility is required before adding any |
| **Touch attachment, the memDAG or coverage** | `kb/dag_semantics.md` (binding) → `core/README.md` → the package. Then run the tests **under `-race`** |
| **Change sync** | `kb/sync_semantics.md` (binding) → `core/core_modules/forward_sync/sync.md` → `core/resilience.md` §5 and §14 |
| **Change anything that drops or limits transactions** | `core/resilience.md` end to end |
| **Add or change an API endpoint** | `api/api.md` or `api/txapi.md` → `api/server/` |
| **Add a `proxi` command** | The wasm-wallet section of `CLAUDE.md` → the canonical templates it names in `proxi/node_cmd/` |
| **Work on the sequencer** | `sequencer/README.md` → the version's README → `core/resilience.md` §13 for the throttling it applies to itself |
| **Add an indexed lookup or change the UTXO layout** | `ledger/multistate/utxo_indexing.md` → the UTXO tuple layout table in `CLAUDE.md` |
| **Investigate a live incident** | `kb/archive/incidents/README.md` first — check whether the symptom is known. Then Prometheus and the node logs |
| **Understand why something was built this way** | `kb/archive/shipped/README.md` — the rejected alternatives are recorded nowhere else |

# Traps

Things that have caused real bugs, collected so they are met before rather than
after. Each is expanded in the document named.

- **"Good ⇒ immutable."** Past-cone traversal is lock-free and only sound
  because a vertex that reached `Good` no longer changes. A functional test run
  passes with this assumption broken — the races are benign-by-monotonicity on
  x86. **Run `-race` after any core change.** (`core/README.md`)
- **Pruning is cache policy and must be invisible.** Never let a protocol-derived
  value depend on what the memDAG still holds. (`dag_semantics.md`)
- **Consumer information is never cleared**, including on detach. Conflict
  detection, mutation generation and cone cleanup all depend on it.
- **Branch values are read, not recomputed.** Coverage delta, supply and the
  other consolidated values of a committed branch are authoritative in
  `branches` and in persisted state. Re-deriving them by walking history is a
  bug.
- **Renaming an EasyFL symbol is a hardfork** — names are hashed into the
  library hash.
- **A lock anyone else can spend must pin its successor in full**, the number
  of constraints included. A free element is a constraint the spender can push
  onto every later spender, and no upgrade removes it. (`kb/library_upgrade5.md`)
- **One signature per transaction** is a protocol invariant, not a limitation to
  work around. It is what makes holder-ID rate limiting and tag-along
  attribution possible.
- **Logs are not the DAG.** They show events in submission order, not the actual
  input, endorsement and chain relationships. Read the raw transaction from the
  txstore (`proxi db txstore get`, or the `dagviz` APIs) before concluding
  anything about topology. Inferring successor relationships from log ordering
  has produced wrong analyses before.
- **`ledger.TimeNow()` in tests** races the ledger state. Derive test timestamps
  from actual output timestamps instead.

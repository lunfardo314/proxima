# DAG semantics — authoritative model and constraint for core development

> **HARD CONSTRAINT** — Authoritative semantic model of the transaction DAG and the memDAG.
> **Binds:** `core/memdag`, `core/attacher`, `core/vertex`, and all attachment / coverage / pruning logic. Evolved only with explicit user approval.

Status: living document. First draft 2026-06-16.

## What this document is

This is the **authoritative semantic model** of the Proxima transaction DAG and
its in-memory cache (the memDAG), and a **hard constraint on any change to the
core** — `core/memdag`, `core/attacher`, `core/vertex`, and the attachment /
coverage / pruning logic they contain. Code in those areas MUST be consistent
with the semantics described here. When a change appears to require violating a
statement below, that is a signal to stop and raise it with the user, not to
bend the model to the code.

Rules for this document:

- It is a **constraint for Claude**, first and foremost. Read it before touching
  the core; keep edits to the core consistent with it.
- It **leads on intended semantics**: where the code conflicts with the intended
  semantics, the code is wrong and must change. But the code is essentially
  consistent with those semantics already (except known drifts), so where this
  document has merely drifted from correct, established behaviour, the *document*
  is corrected instead — the code is never bent to a wrong doc.
- It is **general and implementation-independent**. It describes properties and
  functional behaviour, not data structures or algorithms, except where a named
  structure is itself part of the contract. It rarely descends to code detail.
- It is **evolving**. Semantic constraints will be added and refined over time —
  but **only after the user approves the change to this document**. Do not
  silently restate the code here; this document leads, the code follows.
- It is kept **reasonably short**. Detail, incident write-ups, and fix plans live
  in their own `kb/*.md` files and link here, not the other way round.

It has two perspectives, in order of authority:

1. **Transaction DAG (the tangle)** — implementation-independent. Defined by
   transactions alone. This is the protocol truth; everything else must agree
   with it.
2. **memDAG** — a dynamically maintained cache of the part of the tangle relevant
   to the current time window. The most complex part of the node. Its job is to
   serve the DAG semantics faithfully and cheaply; it may never contradict them.

---

## 1. Transaction DAG (the tangle) perspective

The tangle is a directed acyclic graph whose **vertices are UTXO transactions**
and whose **edges are output-consumption links and endorsements**. It is also
called the UTXO tangle or the transaction DAG. It is defined by transactions
only — independent of any node, cache, or wall-clock time.

### 1.1 Transactions and ledger states

- A transaction consumes outputs, deletes them, and produces new outputs.
- Each transaction `T` deterministically represents **one consistent ledger
  state `S_T`** — the result of applying `T`'s entire past cone to the genesis
  state. This one-vertex-one-state correspondence is the hallmark of the model.
- _ledger state_ and _UTXO set_ are synonyms.
- A transaction is **immutable and deterministic**: inputs and endorsements are
  pre-ordered by fixed indices, so every node derives the identical history. The
  transaction ID commits to the transaction essence.
- Each vertex in the tangle is a **valid** transaction. Validity is a local,
  deterministic property of the transaction: a predicate over the transaction
  bytes and the UTXOs it consumes. The only global input to validation is the set
  of validation rules (constraints), immutably defined mostly in EasyFL plus
  limited Go code.
- The validation rules are designed to support cooperative consensus and the
  efficiency of the memDAG (below).

### 1.2 Past cone and baseline

- The **past cone** of `T` is all transactions reachable from `T` backward along
  consumption and endorsement edges, down to a **baseline** ledger state.
- The tangle is constructed incrementally, transaction by transaction. Each newly
  added transaction becomes a tip of its past cone.
- `T` cryptographically commits to its past cone: **the past cone is deterministic
  and immutable**. The same completed past cone is identical for every participant,
  regardless of how or when they assembled it.
- Any past cone of the tangle is **conflict-free**: it does not contain two
  transactions that directly or indirectly consume the same output (a
  double-spend). This is the definition of ledger consistency and an essential
  property of the DAG maintained by the system. It is the node's responsibility to
  keep every past cone conflict-free; violating this is a major inconsistency and
  the system cannot proceed.
- Two transactions on the tangle may still conflict with each other; they simply
  cannot both belong to one past cone. The two conflicting transactions then
  belong to two different past cones with different tips.
- A past cone is a consistent ledger of transactions with a deterministically
  defined ledger state.
- In general, the cost of finding a conflict in a past cone of the DAG is
  _unbounded_: a double-spend may lie at any distance back to the genesis state,
  i.e. it grows with the tangle. This general property is very inconvenient for
  the implementation and can be abused for attacks.

### 1.3 Sequencer and branch transactions. Baseline

The ledger timeline is divided into **slots**, and slots into **ticks**.
Purposefully designed transaction validity constraints bound the conflict-search
traversal distance:

* Some transactions are marked as **sequencer transactions** (a sequencer
  transaction is also called a **milestone**). They form **chains** within a past
  cone. Only sequencer transactions can endorse others, and only within the same
  slot — cross-slot endorsements are not possible.
* Some sequencer transactions are **branch transactions**. A branch transaction
  sits on the _slot edge_.
* A branch transaction always consumes the **stem output** of the predecessor
  branch transaction on some previous slot edge. This makes all branch
  transactions on the same slot edge mutually conflicting — intentionally. Hence
  each past cone contains a single sequence of branch transactions back to
  genesis.
* Branch transactions form a tree along their stem links. Within any one past cone
  they reduce to a single linear chain, so any two branch transactions in that cone
  always belong to the same lineage.
* The _ledger state_ corresponding to a branch transaction is committed to the DB
  as a separate object identified by the branch transaction ID. Checking whether a
  given UTXO belongs to that state is ~O(1).
* Each valid sequencer transaction has exactly one deterministically defined
  **baseline** (or **baseline state**): a branch transaction. The local validity
  rules enforce this by requiring a defined **baseline direction**.
* The _baseline direction_ of a sequencer transaction `T` is, in this order:
  (a) an **explicit baseline** declared by the transaction; (b) its chain
  predecessor, when that is a sequencer transaction of the same slot (a branch
  included); (c) for a branch transaction, its chain predecessor, the milestone of
  an earlier slot it extends; or (d) the sequencer transaction endorsed by `T` at
  index 0. There are no other options — the baseline direction is always defined
  for a sequencer transaction.
* The **baseline state** is thus **implicitly defined** for any past cone of a
  sequencer transaction by the _baseline direction_ rule. It guarantees that in a
  bounded (finite) number of baseline-direction steps (usually 1–2) the walk
  reaches a branch transaction — the _baseline branch_ — with committed state.
* The baseline branch is usually in the same slot as the sequencer transaction;
  the explicit-baseline case is a rare exception. The genesis state is the
  baseline of the *full* past cone.

### 1.4 Rooted outputs and the baseline frontier

- Relative to a chosen baseline state, an output (or the transaction producing it)
  is **rooted** when it belongs to that baseline state — i.e. it is part of the
  committed UTXO set the baseline represents.
- Walking `T`'s past cone toward the baseline, the walk **terminates at rooted
  vertices**: a rooted vertex's own history is already folded into the baseline,
  so there is nothing further to descend. The set of rooted vertices forms the
  **baseline frontier** of the cone.
- The **attachment budget** is a global constant capping the number of
  transactions and UTXOs in a sequencer transaction's past cone down to its
  baseline frontier. It is computed deterministically from the tangle, so a
  transaction with too heavy a past cone cannot appear.
- The bounded distance from any sequencer transaction to its baseline, together
  with the attachment budget, caps the worst-case cost of traversing the past cone
  of any sequencer transaction down to the baseline.
- Rootedness of non-sequencer transactions is **baseline-relative and
  sequencer-subjective**: the same non-sequencer vertex may be rooted for one
  transaction's baseline and not-rooted (still in the live delta) for another's.
- The portion of the past cone **above** the frontier — the not-rooted vertices —
  is the transaction's **delta**: the new history `T` adds on top of its baseline.

### 1.5 Ledger coverage and consensus

- The **ledger coverage delta** of `T` is the sum of amounts of all baseline-state
  outputs consumed by `T`'s past cone — how broadly `T` covers its baseline. (The
  sequencer output of the baseline branch is always included in the sum.)
- **The coverage delta is decided by the DAG.** Which outputs count is a pure DAG
  fact: the baseline-state outputs consumed in `T`'s past cone. No timestamp
  decides whether an output counts. An output's weight is determined by the output
  itself and may only decrease with its age (the frozen coverage of a sequencer
  chain output, which vanishes after the freeze window), never increase. A builder
  therefore cannot raise the coverage delta of a transaction by choosing its
  timestamp.
- The **ledger coverage** (or **coverage**) of `T` is computed across the unique
  branch chain as a slot-weighted sum, with weights decaying into the past.
- Coverage is **deterministic over the real DAG** for each sequencer transaction
  `T`. The termination and boundedness of the past-cone walk at the baseline
  frontier are exactly what make the computed coverage well-defined and identical
  for every node — *given the same transactions in the past cone*.
- Consensus is the **biggest ledger coverage rule**: token holders, via
  sequencers, gravitate to the ledger-state delta with the largest coverage.
  Conflicts are resolved implicitly — the conflicting branch/transaction with
  smaller coverage is **orphaned**. There is no separate ordering or voting step,
  and no fork choice rule (D11): a sequencer, being a token holder, simply seeks the
  best future for the transactions it creates.
  Coverages are compared only at one common slot, every part halved per slot of
  distance (D8).

### 1.6 Invariants the implementation must preserve

These follow from §1.1–§1.5 and bind every core change:

- **D1 — Determinism.** Any value the protocol derives from a transaction (past
  cone membership, conflict status, coverage, mutations) depends only on the
  transactions and the chosen baseline, never on cache state, wall-clock time, or
  the order/fragment in which a node happened to learn the transactions. (The
  protocol value is always deterministic; a node's *local enforcement* of it is
  relaxed only in the documented snapshot-boundary window — §2.4.)
- **D2 — Walk terminates at the baseline frontier.** Attachment must descend the
  not-rooted delta until every branch of the walk reaches a rooted vertex, *for
  any baseline, at any depth, regardless of the vertices' timestamps*. Shrinking
  what is *retained* is allowed; shortening or skewing the *walk* is not.
- **D3 — Conflict-freeness.** A transaction is valid only if its past cone is
  conflict-free; the implementation must detect any double-spend within the cone.
- **D4 — Branch finality.** A branch is committed state. Its rootedness and its
  consolidated values (coverage delta, supply, frozen coverage, …) are authoritative
  in persisted state / the `branches` module, and must be read from there rather
  than re-derived by walking the branch's history.
- **D8 — Coverage is compared at one slot.** The absolute coverage of a branch `b`
  at its own slot `s` is `A(b) = L(p) >> (s − s_p) + Δ(b) >> (s − s_p − 1)`, where
  `p` is its predecessor branch at slot `s_p`, `L(p)` the stored ledger coverage of
  `p` and `Δ(b)` the coverage delta of `b`. Every part is halved once per slot
  between the state it covers and `s`: the delta covers the state of `p`. It is
  computed in one step from stored values, never by walking the branch chain, so the
  only recurrence in the system stays the ledger's own (`L(b) = L(p) >> K + Δ(b)`).
  Measured at a slot `S ≥ s`, it is `A_S(b) = A(b) >> (S − s)`. Coverages may be
  compared only as `A_S` at one common slot `S`. Comparing deltas, or coverages of
  different slots, is not a coverage comparison. For a normal branch (`s_p = s − 1`)
  `A` is the stored ledger coverage; a branch on a deep baseline starts near zero,
  so an old fork can never win against a young lineage. Added 2026-11-09
  after a branch on a baseline 393 slots old replaced the latest reliable branch;
  application in `kb/branch_comparison.md`.
- **D9 — Consensus reads no aggregate of the ledger state.** Consensus values
  (coverage, validity with the branch eligibility gate, health, the latest reliable
  branch) are
  functions of a transaction's past cone down to its baseline, of the values carried
  by those transactions (the stem aggregates among them), and of point lookups in the
  baseline's state of the outputs the cone consumes. They never depend on an
  aggregate over the ledger state: no scan, enumeration or total of the state that no
  transaction carries. The state can grow without bound; what consensus reads stays
  bounded by the cone. The reference score is bound by it too (D5), because every
  node computes it, although it is a heuristic input (D11), not a consensus value.
  Add-ons outside the consensus path (the sequencer's delegation
  pool, wallets, node monitoring, the API) are not bound by it. Added 2026-11-29.
- **D10 — Inflation is earned per transit; the branch bonus is only ever added.**
  Every chain output that transits into a new slot is entitled to exactly one slot of
  chain inflation on its predecessor's inflatable amount (the token balance; for a
  sequencer chain, the balance plus its frozen coverage), whatever the number of slots
  crossed. A same-slot transition and a chain origin earn none; the mine chain mints
  by its own rule. The branch inflation bonus is paid only on the sequencer output of
  a branch transaction, and always in addition to that output's chain inflation, never
  instead of it: that output carries exactly its one slot of chain inflation plus the
  bonus, so winning a branch never costs the winner anything. No other output of a
  branch carries the bonus. The stem's slot inflation is the sum of both components.
  In force from library upgrade 9 (`kb/library_upgrade9.md`); before it the ledger
  paid the bonus instead of the branch output's chain inflation, a defect against the
  model of `kb/inflation.md`. Added 2026-11-30.
- **D11 — There is no fork choice rule.** No protocol rule selects a branch or a
  lineage. What other ledgers call a fork choice rule exists here only as part of a
  sequencer's strategy, a heuristic, just as a proof-of-work miner is free to choose
  any strategy for what to mine on, all of them ultimately seeking the greatest block
  height. Consensus is two things, which every node computes identically:
  **validity** (the ledger's constraints, the branch eligibility gate among them, and
  the nodes' checks of declared values: the coverage delta, the stem values) and the
  **biggest ledger coverage** (branch health and the latest reliable branch, from
  classical coverage compared at one slot, D8). What a sequencer extends and endorses
  is its own **heuristic**: the score, the tie-break term, the lottery ranking,
  candidate filters and any ordering among candidates. The reference sequencer's
  heuristic is a recommendation, and any sequencer may use another. Validity, health
  and the latest reliable branch never depend on it, so a heuristic can cost the
  sequencer using it (its branches left out, its bonus lost) but can never make nodes
  disagree. A heuristic's purpose is to seek the biggest coverage, measured by the
  score; inside the reference heuristic, a criterion other than the score deciding
  between candidates is a defect of that heuristic, not a rule of the protocol.
  Whatever must bind everyone is a ledger rule or part of the coverage computation,
  never a ranking. The fairness of the branch lottery rests on that incentive (seeking
  the biggest score pays), not on a rule. Added 2026-12-03.

### 1.7 Adjusted coverage: the sequencers' decision score

**The root need: coverage cannot grow forever.** The coverage of §1.5, here called
**classical coverage**, must stay bounded, so it is not a running total. At every
baseline it is reset in a non-linear way: the coverage inherited from the baseline is
halved, and the delta starts again from 0, counted against the baseline's state. The
same value therefore weighs differently depending on which side of a baseline it falls:
in full while it is in a delta, at half once a branch has committed it. This reset is
necessary, and it opens a choice to whoever decides where a branch is cut. A branch
built on an early milestone of the previous slot leaves that slot's activity out of
its state. The later spends then fall into the deltas built on it and count in full,
where on a branch that already contains them they count at half. A lineage can thus
gain coverage by consolidating one slot late, without covering more of the ledger.

The **adjusted coverage** keeps the reset and removes the choice. It counts only value
entering the baseline's own history, so where the branch was cut no longer changes
what the delta is worth. It is a second metric, beside the classical one. It steers
the sequencers' choices and nothing else. Design and derivation:
`kb/coverage_adjustment.md`.

Definitions, all read from transactions:

- **Baseline of a sequencer transaction**, `β(v)`: the branch reached by following
  baseline directions (§1.3) from `v`. For a branch, the baseline of its own delta is
  the previous branch on its lineage, the producer of the stem output it consumes.
- **Descent**: `v` descends from branch `B` when `β(v)` is `B` or a later branch of
  `B`'s lineage.
- **Inside set** `I(T)`, relative to `B = β(T)`: `T` itself, every sequencer
  transaction of `T`'s delta that descends from `B`, every transaction of the delta
  that consumes an output produced by a member of `I`, and every non-sequencer
  transaction of the delta one of whose outputs a member of `I` consumes. The last
  two rules are applied until nothing changes. The rest of the delta is
  **outside**. A payment a member consumes is thus a member, with whatever payments
  it spends, and its spends count where they are made, as in the classical
  coverage; sequencer history of another lineage never joins this way, which is
  what the adjustment is for. A payment that hands one output to a member and
  another to sequencer history of another lineage is a member as a whole: its
  spends count in full, bounded by its own inputs.
- **Adjusted coverage delta** `Δb(T)`: the sum of the weights (as in §1.5) of the
  outputs consumed by a member of `I` and produced outside `I`, that is, outputs of
  the baseline state or of outside transactions, plus the baseline sequencer output
  rule of §1.5. In words: value entering the baseline's own history, counted once,
  whatever path it takes there. What an outside transaction hands in counts without
  the inflation that transaction minted (a mine reward, chain inflation): minted
  value is not on the ledger yet, and the classical coverage, which counts only
  baseline-state outputs, never counts it either. Minted value routed through a
  further outside transaction before it enters is still counted; it is bounded by
  what one transaction can mint.
- **Adjusted coverage** (the **score**): of a branch `B` with previous branch `P`,
  the classical coverage of `P` decayed to `B`'s slot plus `Δb(B)`. Of a non-branch
  `T` on `B`: the score of `B`, decayed exactly as classical coverage decays, plus
  `Δb(T)`. Only the latest branch's delta is adjusted; older history enters through
  the classical coverage of `P`.
- **Shared part of a branch's delta** (from the activation slot of the node release
  that introduces it, `kb/shared_coverage.md`): for a branch `B` of that slot or
  later, `Δb(B)` above is computed over the shared part of `B`'s delta only, and the
  branch's tie-break term is added. The **reference** `D` is the classical coverage
  delta of `P`, as declared on its stem, not halved. The **latest milestone** of a
  sequencer chain is its milestone in `B`'s delta descending from `P` with the latest
  timestamp, `B` itself and `B`'s chain predecessor excluded: for `B`'s own chain it
  is the milestone before its final. No sibling can contain another issuer's final
  (no milestone after tick 119, and one tick between an endorsement and what it
  endorses), so counting it would weigh content with the issuer's capital in its own
  branch only. A past cone is conflict-free, so it holds one line of each chain and
  the latest milestone is unique. From slot 601000 a chain whose latest milestone has
  its sequencer output spent in the delta by anything other than a milestone of the
  same chain has **ended** and has no latest milestone: its capital is held elsewhere
  in the delta and would count twice. The **weight** of a chain is the weight (as in §1.5) of the
  sequencer output its latest milestone produces, at that milestone's timestamp. The
  **support** of a transaction of the delta is the sum of the weights of the chains
  whose latest milestone's past cone contains it; it may exceed `D`. The **shared
  part** is the set of transactions with twice their support above `D` and, if of the
  slot before `B`'s, stamped at or before tick 100 (the **cutoff**; an earlier slot's
  are not limited, and milestones up to tick 119 still count as support); support never
  decreases toward the past and the cutoff only drops later transactions, so it is
  closed under the past cone. `B` is not a member
  of it, and the baseline sequencer output rule counts the bonus of `P` back only
  when that output's weight is counted. In words: content of the delta counts only
  when chains holding, together, more than half of what `P` consolidated took it in,
  so content no such majority could see or include adds nothing to the score. `D` is
  carried by `P`, so what `B` contains or leaves out cannot change it. The guarantee
  holds while an attacker's holdings (balance plus the frozen coverage it commands)
  stay below `D / 2`; a healthy `P` consolidated at least 7/12 of the supply, so
  holdings below 7/24 of the supply suffice. It does not cover the end of the slot: a
  milestone no sibling could take in, the issuer's latest or one withheld, carries its
  chain's weight in its own branch, and can lift public content within the cutoff that
  honest chains hold just below `D / 2`. No rule on the past cone tells such a milestone
  from an honest one nobody has taken in yet; the cutoff bounds what it can lift, and the
  sequencer's late-arrival policy (node policy, `kb/shared_coverage.md`) passes over a
  branch built on a milestone that arrived late. With `D` 0 nothing is shared. The
  score of a non-branch `T` is unchanged.
- **Oracle data of a branch** (from the node release that introduces it, the
  commitment enforced from a slot that is a constant of that release,
  `kb/oracle_data.md`; added 2026-12-06, amended twice on 2026-12-08, renamed
  from "oracle values" on 2026-12-10 and amended on 2026-12-13 with the user's
  approval; not the stem's tuple once called oracle data, now `DAGDeltaData`):
  the map key → (sequencer ID → value) derived from the declarations in the
  sequencer outputs of the non-branch sequencer transactions of
  `B`'s delta, each sequencer's declaration being the declared set of its latest
  transaction in the delta that declares anything; its keys are ranked by the
  capital of the sequencers declaring them, read off their sequencer outputs, and
  the ranked list is cut to a fixed size bound. It is a function of `B`'s delta
  only (D1, D9). A branch may commit to it on its stem; if it does, it is
  invalid from that slot when the commitment differs, a mismatch before it
  being only logged, and if it does not, its oracle data is uncommitted. It enters no other value: not coverage, the score,
  eligibility, health or the latest reliable branch.

Roles:

- **Classical coverage keeps every role it has**: validity (the declared coverage
  delta and its advance), the sequencer's eligibility rules, branch health, the
  latest reliable branch and the stored branch values (D4). The adjusted coverage is
  never validated, never stored in committed state, never read from it.
- **From an activation slot**, a constant of the node release, the reference
  sequencer chooses what to extend and endorse by the biggest adjusted coverage among the candidates
  eligible by classical coverage. Ties are broken by the baseline branch's tie-break
  term, a draw nobody can choose (from library upgrade 7 σ·u − B,
  `kb/library_upgrade7.md`; from library upgrade 9 the capital-weighted lottery,
  `kb/library_upgrade9.md`), then the transaction ID; before upgrade 7, by the branch
  inflation bonus. Before that slot the score is the classical coverage.
- The reference sequencer therefore seeks the biggest coverage of §1.5, from the
  activation slot, as the biggest adjusted coverage among transactions admissible by
  classical coverage. The adjusted coverage is a heuristic (D11): it matters to
  consensus only through the sequencers' choices, never through validity, health or
  the latest reliable branch.

Invariants, beside D1-D4:

- **D5 — The score is decided by the DAG.** It depends only on the transactions of
  `T`'s past cone down to its baseline and on the values the previous branch carries
  (its stored classical coverage and, for the shared part of a branch's delta, its
  coverage delta); D9 applies to it. D1 applies to it unchanged. It is computed only on a complete
  past cone, never on a partial one, and nothing derived from a missing transaction
  is kept.
- **D6 — Classical coverage is untouched.** Computing the score changes nothing in
  classical coverage, mutations, conflict detection or the walk (D2, D3).
- **D7 — A score exists only where its inputs do.** The score of a candidate needs
  `Δb` of its latest branch, computed from that branch's past cone when this node
  attached it against its true baseline. Where it does not exist (a node fresh from
  a snapshot or restarted before it attaches a branch, a branch attached against a
  substituted baseline, §2.4), the sequencer decides by classical coverage until it
  does. The fallback is the rule of a sequencer that has not upgraded: it can cost
  the node, never commit the network to anything new.

---

## 2. memDAG perspective

The memDAG is the node's **in-memory cache of the part of the tangle relevant to
the current time window**. It is volatile, asynchronous, and per-node: different
nodes hold different fragments at different moments. Its purpose is to serve the
DAG semantics of §1 efficiently; it is never an alternative source of truth.

### 2.1 What the memDAG is

- A set of in-memory transaction representations (vertices), cached so the node can
  attach new transactions and compute coverage and mutations without re-reading the
  store. A vertex may be fully known or still **virtual** — referenced by others but
  with its own transaction not yet received.
- It is **continuously pruned** by time so it stays bounded. Pruning is a cache
  policy and is **invisible to the protocol** (D1): the backing transaction store
  (`txstore`) and the persisted branch states are the durable record, and anything
  the memDAG drops can be reconstructed from them when needed.
- Vertices are held through weak references plus targeted strong references, so a
  vertex with no live need is reclaimed automatically.

### 2.2 The past cone as a cache of the walk

- During attachment of a sequencer transaction, the **past cone** (`PastCone`) is
  the working, compressed cache of the §1.2 walk: the not-rooted **delta** plus the
  part of the **baseline frontier** (§1.4) that the delta consumes. It exists to
  make conflict detection (D3) and mutation generation cheap and deterministic (D1).
- The past cone must hold **exactly what those computations need**, no more:
  - **Must keep:** the not-rooted delta, and every rooted vertex with a UTXO
    **consumed by a not-rooted transaction** — the **consumed boundary**, which
    feeds coverage and mutations.
  - **May drop:** any vertex already rooted in the baseline that is **not** consumed
    by a not-rooted transaction. It contributes nothing to the delta, coverage, or
    mutations. Older baseline-ancestor branches are exactly this category.
- The criterion for "safe to drop" is **"rooted and not consumed by a not-rooted
  transaction"** — never "older than slot X" and never a merge-relative in-state
  flag. Dropping by timestamp or by a stale flag removes consumed-boundary vertices
  and corrupts coverage; this has caused real regressions (see the working docs in
  §2.8).
- **A vertex keeps its consumer information for its whole lifetime.** Each vertex
  records which transactions consume its outputs — information gathered as the DAG is
  built. The past cone relies on it to know what the not-rooted delta consumes, which
  is the basis for conflict detection (D3), mutation generation, and the "safe to
  drop" criterion above. It MUST NOT be discarded while the vertex exists — in
  particular **not when the vertex is detached**. A detached vertex left in a cone
  without its consumer information looks unconsumed, so cleanup wrongly drops it and a
  needed mutation is lost. It refers to its consumers weakly: a cone holds its own
  members, so every consumer a cone computation can see stays recorded, while a
  consumer nothing else needs is reclaimed. Held strongly, it pinned memory whenever a
  young vertex held an old one: the old vertex then kept every later consumer, and
  through them the whole forward cone, alive (M4).

### 2.3 Branches in the memDAG

- A branch vertex in the memDAG carries **no past cone**. Its history is committed
  state (§1.3, D4); retaining a clone of its cone serves nothing and pins the entire
  ancestor history in memory.
- A branch's consolidated values are read from the **`branches` module / persisted
  state**, never stored on or recomputed from the vertex.
- A finalized rooted branch sitting inside another cone is harmless dead weight: it
  carries no onward references, so it need not be force-removed for correctness —
  only cleaned when it contributes nothing.

### 2.4 Snapshot

A **snapshot** is a serialized **committed ledger state** of one branch — the full
UTXO set at that branch, plus the ledger identity and the upgrade-library chain.
It is the unit of state recovery, DB compaction, network bootstrap, and genesis
distribution. A node that has no DB (or a corrupted one) starts from the latest
snapshot instead of replaying from genesis.

Base facts and properties:

- A snapshot is identified by, and corresponds to, a single **branch transaction**
  (the _snapshot branch_, `branches.SnapshotBranchID`). Its slot is the
  _snapshot slot_. Everything in the snapshot is final, committed state.
- The snapshot is a **static floor**: the part of the tangle at and below the
  snapshot slot is fixed committed state; the memDAG above it is the dynamic,
  pruned cache. The two meet at the static/dynamic boundary (§2.5).
- **Rootedness against the snapshot is presence in the snapshot state, never age.**
  Ledger time is not a criterion: a transaction is rooted iff its output is present
  in the snapshot UTXO set (a finite trie lookup). An older (lower ledger-time)
  transaction that is *not* in the snapshot state is **not** rooted-via-snapshot.
- **TxID-TTL caveat.** A transaction's *txID record* may be garbage-collected from
  the trie once it is old enough relative to the snapshot, even though its effects
  were committed. So a presence lookup can return "absent" for a legitimately
  committed, very old transaction. The node closes this gap with a bounded
  heuristic: a transaction older than the snapshot by more than the txID TTL is
  treated as known-to-the-snapshot. This is **not** age becoming a rootedness
  criterion — it only covers the case where the txID *entry itself* expired; a
  forged old transaction is still rejected by constraint validation.
- A node may still receive (gossip/pull) transactions with timestamp **below** the
  snapshot slot. These do not break determinism — their effects are baked into the
  snapshot UTXO set — but they are a rich edge-case source at the boundary.
- **Edge case — pre-snapshot baseline.** A sequencer transaction that is not in the
  snapshot state yet is older than it has a baseline branch from *before* the
  snapshot. Solidifying *this particular* sequencer transaction terminates its walk
  at its baseline branch and never traverses beyond it — so the pre-snapshot
  baseline's own past cone is not needed here. (Solidifying branch past cones in
  recursive syncing is a separate process; the not-traversing-beyond-the-branch
  rule is about attaching a given sequencer transaction.)
- For the consistency check, all the node needs is the **branch ID** of the
  pre-snapshot baseline branch — to verify it belongs to the **same lineage as the
  snapshot**. It does not need that branch's record, and the check is decidable
  from the snapshot state alone.
- **Relaxed determinism near the snapshot.** Pre-snapshot branches may be absent
  from the DB entirely. Their absence limits the node's ability to compute certain
  global values: the **coverage delta** needs the balance of the sequencer output
  on the baseline branch, which is unavailable when that branch record is gone.
  The node must recognize this edge case and **relax enforcement of determinism
  (D1) for the single boundary slot** — milestones whose baseline branch is *older
  than the snapshot*. Since full coverage depends on the delta, full-coverage
  enforcement is relaxed the same way. It is one slot wide, not a counted window:
  the snapshot branch's own sequencer-output balance is part of the snapshot UTXO
  set, so every milestone from the next branch onward (baseline = the snapshot
  branch) has the data it needs and is enforced normally. In code the relaxation
  is keyed to baseline availability (baseline slot not older than the milestone /
  baseline branch record absent), not to a slot counter.

### 2.5 Pruning and the static/dynamic boundary

- Pruning removes vertices by **wall-clock age** and **ledger-time age**, and
  reclaims deep-confirmed (rooted) history. Because rootedness is baseline-relative
  (§1.4), age-based pruning can in principle evict a not-rooted fragment that some
  live transaction's walk still needs — the tension between a bounded cache and a
  possibly-deep not-rooted delta is the core difficulty of this subsystem.
- The boundary between the static snapshot (§2.4) and the dynamic cache — where
  rooting determination, eviction, and asynchronous arrival all meet — is the most
  edge-case-prone region.
- Constraint: pruning and snapshot handling must never make the node compute over
  an **incomplete or stale** fragment of a live delta. If the data a deterministic
  computation needs is not in the cache, the node must reconstruct it from the
  durable store / refuse to finalize — not silently compute a wrong value.

### 2.6 Standing constraints for memDAG / attacher changes

- **M1.** Pruning, GC, and past-cone trimming are cache policy and MUST be
  invisible to protocol-derived values (D1). If a change alters a coverage,
  conflict, or mutation result, it is wrong by construction.
- **M2.** Never shorten or reorder the attachment walk to bound memory. Bound what
  is *retained*, using the §2.2 "rooted and not consumed by a not-rooted tx"
  criterion. (Compare: D2.)
- **M3.** Branches hold no cone and no recomputed coverage; read consolidated
  branch values from the `branches` module / persisted state (D4, §2.3).
- **M4.** A vertex keeps its consumer information for its whole lifetime; never
  clear it, including on detach (§2.2). Conflict detection, mutation generation and
  cone cleanup depend on it. It refers to consumers **weakly**: an entry lapses only
  when its consumer has been reclaimed, and a reclaimed consumer is in no cone, so no
  computation can miss it. Held strongly it was a leak source: any young vertex
  holding an old one (a bootstrap re-spending an old output every slot, a late
  milestone's cone) kept the old vertex's whole forward closure in memory.
- **M5.** When changing anything that feeds coverage / mutations / frozen
  computations, add a **temporary equality cross-check** (old way vs new way,
  assert equal) and validate on an access node before trusting it. Determinism
  violations here are fatal to consensus.
- **M6.** Do not introduce caches of external mutable state or reference counting
  to manage cache lifetime; prefer recomputing at the read site from authoritative
  state. (General project rule, load-bearing here.)
- **M7.** Abandonment bounds an attacher's lifetime, not a vertex's chance to
  solidify. A milestone attacher that gives up without a verdict (at the memDAG
  TTL or at a pull deadline) leaves its vertex neither Good nor Bad, and nothing else attaches it again.
  An attacher that finds such a dependency restarts its attachment (reattach when
  detached, revive in place when not), at most once per pull deadline per dependent, and a restarted
  attacher's TTL counts from its own start. Waiting on an abandoned vertex instead
  wedged a catching-up node: every later milestone waited on it in turn, in waves
  that held the attacher cap. While forward sync drives a depth-cap target, the
  restart is deferred for milestones ahead of that target: they cannot solidify
  before it commits, so reviving them only re-creates traffic that times out again.
  The vertex stays eligible once the target passes its slot; this defers the
  restart, it does not bound the vertex's chance to solidify.

### 2.7 Conflict detection in the past cone

D3 requires the past cone to be conflict-free. The test the attacher applies has
two conditions; a vertex is BAD if either holds:

- **more than one consumer of the same output inside the cone** — the direct
  double-spend;
- **the vertex is flagged as being in the baseline state, the state no longer
  holds that output unspent, and the cone's consumer of it is not itself in the
  state.**

The first is unambiguous. The second is not: it fires identically for three
different causes — a genuine fork, where the state's consumer is some third
transaction; a vertex wrongly flagged as in-state, where the output was never in
the state at all; and a consumer that the cone's filter missed. Anything
touching this branch must keep the three distinguishable, in diagnostics if not
in the return value. Collapsing them into one flat "conflict" verdict has cost
real investigation time.

Both conditions rest on the **flag monotonicity contract**: past-cone flags only
ever go up, and once a vertex is marked as being in the baseline state that mark
is never cleared. Two consequences are load-bearing — a *positive* answer is
never re-checked, and a *negative* one may be stale. Code may rely on the first;
it may not assume the second. Consumer information is likewise never cleared
(M4).

Determinism binds the conclusion, not the path. The order in which dependencies
resolve, which merges happen first, when GC runs, how many attachers race on
overlapping cones — all of that may differ between nodes and between runs. What
may not differ is the binary answer, for the same cone and the same baseline
(D1).

### 2.8 Known open tension

The cache is bounded by age, yet a transaction's not-rooted delta may legitimately
be deep — most acutely during catch-up against an old snapshot floor. Reconciling
the two is an unresolved policy decision, to be **made explicitly with the user**,
not patched silently.

The hard part is that two scenarios look alike but want opposite handling: a
whole-network cold start on **emptiness** versus catching up on an already **live**
network. So the prerequisite to any mitigation is **detecting which one it is** —
either an operator's decision, or the node **waiting for gossip a while** and
inferring liveness from whether fresh activity arrives. The two directions below
then map one to each scenario:

- **Cold start on emptiness — age the cache by wall-clock, not ledger time.** The
  gap between an old snapshot slot and the present is mostly empty, so few vertices
  fall in it. Aging a vertex by *when it entered the cache* (recently, during
  catch-up) rather than by its old ledger time keeps the freshly-received not-rooted
  delta alive while it is still needed.
- **Live network — do not cold-start from an old snapshot at all.** Prefer to
  **find a younger snapshot in the network and cold-start from that**; failing that,
  **refuse to sync from a snapshot older than a bound** (e.g. ~500 slots). To switch
  safely, require the younger snapshot's state to **contain the older snapshot's
  branch ID** — proving the two share a lineage.

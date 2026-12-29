# CLAUDE.md

This file provides guidance to Claude Code (claude.ai/code) when working with code in this repository.

## Project Overview

Proxima is a DAG-based cooperative distributed ledger written in Go (~80K lines,
plus ~42K of tests). UTXO transactions are the vertices of a DAG called the
**tangle** — no blocks, no mempool. Consensus comes from the **biggest ledger
coverage rule**: like Bitcoin's longest chain, but measured in token coverage of
the ledger state rather than proof of work. Token holders converge on it by
cooperating, which is also the most profitable thing each can do — hence
_cooperative consensus_.

**[`ARCHITECTURE.md`](ARCHITECTURE.md) is the system reference** and carries the
complete index of every document in and around the repository. Start there for
anything structural; this file is working rules.

Ecosystem dependencies:
- `github.com/lunfardo314/easyfl` — EasyFL scripting language for UTXO constraints (covenants)
- `github.com/lunfardo314/unitrie` — trie and Merkle structures for the multi-ledger state
- `github.com/lunfardo314/lunfardo314.github.io` — the public documentation site

## Knowledge base
Main reference point is `CLAUDE.md`.

Directory `kb` holds design notes, plans, findings and session reports.
Claude should use it as a persistent and incrementally-improved knowledge base
about the Project, and should maintain its index here in CLAUDE.md.

**IMPORTANT — read before touching the core.** Two documents are **hard
constraints**, not notes:

- [`kb/dag_semantics.md`](kb/dag_semantics.md) — the authoritative
  semantic model of the transaction DAG (the tangle) and the memDAG. Binds any
  change to `core/memdag`, `core/attacher`, `core/vertex`, and the attachment /
  coverage / pruning logic.
- [`kb/sync_semantics.md`](kb/sync_semantics.md) — the authoritative
  model of how a node catches up with the network. Binds
  `core/core_modules/forward_sync`, `core/attacher`, `core/workflow`,
  `sequencer`, `node`.

Keep core changes consistent with both; each is evolved only with explicit user
approval. One invariant of `dag_semantics.md` binds every consensus value in particular:
**D9, consensus reads no aggregate of the ledger state** (coverage, the score,
eligibility, health and the latest reliable branch come from a transaction's past cone, the
values it carries and point lookups, never from a scan of the state). From library upgrade 9, **D10: inflation is earned per
transit and the branch bonus is only ever added** to the branch output's one slot of chain
inflation, never paid instead of it. **D11, there is no fork choice rule**: consensus is validity
plus the biggest classical coverage (health, the latest reliable branch, D8); what a sequencer
extends and endorses, its score, tie-break and lottery ranking included, is its own heuristic,
which can cost it but never make nodes disagree; whatever must bind everyone is a ledger rule or
part of the coverage computation, never a ranking.

### Developer documentation

**`ARCHITECTURE.md`** (repo root) is the developer front door and holds the
**complete index of every document** in and around the repository, each with a
line on when to read it. It is not duplicated here: keep the index there, and
this file for working rules.

**A developer document lives in the package it documents.** There is no `docs/`
directory. Two span packages rather than sitting in one, and are the ones worth
knowing about before you touch anything:

- `core/resilience.md` — spam and DDoS protection, survivability and recovery,
  plus every gate on the transaction path. Read before changing anything that
  rejects, drops, defers or rate-limits a transaction, and when a node is
  shedding load.
- `ledger/limits.md` — size and count ceilings, and which of the four layers
  enforces each.

The user-facing operational guides (`run_standalone`, `run_access`,
`run_sequencer`, `node_config`, `wallet_config`, `proxi`, `delegate`,
`testnet`) live on the public docs site under `participate/`
(`github.com/lunfardo314/lunfardo314.github.io`,
`https://lunfardo314.github.io/#/participate/...`); repo links point at those
URLs.

The documentation effort and the reorganization are both finished and archived
(`kb/archive/shipped/docs.md`, `kb/archive/shipped/kb_reorg.md`) — read either
for how things reached their present shape, neither as a plan.

### `kb/` index

Every document opens with a status blockquote — `HARD CONSTRAINT`, `LIVE`,
`RESEARCH`, `SHIPPED` or `RESOLVED`. Trust that line over the
document's own prose: during the 2026-08-24 reorganization, fourteen documents
were found describing themselves wrongly, usually calling a shipped feature
unimplemented.

**The working set.** Thirty-eight documents: the two hard constraints, the eighth library upgrade (the burn of the frozen funds, listed at slot 357000) with its annex of burned outputs, the cold wallet of the consolidator, the watch summary of `proxi`, the shared part of a branch's score (node release v1.8.2), the oracle data of a branch (node release v1.9.4), the oracle page and its API (v1.9.11), the audit of the branch health threshold, the ninth library upgrade (the branch lottery, listed at slot 447960), the spec of key rotation for chain accounts (not built), the seventh library upgrade (listed at slot 283000), the chosen spec of library upgrade 6 (mine chain proof of work, not built), the branch comparison spec applying D8 (built in v1.6.2), eight live
specs, two specs not yet implemented (sequencer succession, forced delegation), the sequencer versions and the two stages of the coverage adjustment (stage 1 built as sequencer `v2`; stage 2 built as sequencer `v3`, the default from v1.4.0, activated at slot 138000), the fifth library upgrade (live since slot 153000), the fourth library upgrade (live since slot 137000), the second library upgrade (listed, activating at slot 45000), the mine transit settlement and the first library upgrade (both live since slot 29000), the library proof and the witness endpoints, and two take 1 documents, the todo of
breaking changes and the top-up spec. The take 1 branch `develop-take1` was folded into `develop` on 2026-10-08 (`v0.11.0-testnet`) and deleted; everything it carried is on `develop`. Nothing is queued on `develop`, and there
is no longer a meta tracker — the documentation effort closed on 2026-09-03.
Audited against `develop` and a running node the same day.

| Doc | Status | Topic |
|-----|--------|-------|
| `dag_semantics.md` | constraint | Semantic model of the tangle and the memDAG, invariants D1-D11 (D11: no fork choice rule). Read before touching the core. |
| `sync_semantics.md` | constraint | Semantic model of how a node catches up. Read before touching sync. |
| `inflation.md` | live | The two components of inflation: the arithmetic, closed forms, overflow analysis and the `proxi util inflation_emulation` tool. The user-facing half is on the docs site. **Two of its claims reached the site wrong before being caught** — verify against `ledger/def/{inflation,chain}.easyfl` before quoting it. |
| `compact.md` | live | Spec for the enhanced `proxi node compact`: scan by category, category-selective and parallel multi-round compaction, auto mode. **The scan is built** — `proxi node compact scan`, any account, counting BOTH what is indexed under it and the publicly-abandoned dust anyone may claim; everything that builds transactions is a NOT-IMPLEMENTED stub. Read before issuing several transactions from one wallet: the per-sender pace gate drops timestamps closer than `TransactionPace` **silently**, since API submit is async. |
| `consolidate.md` | live | **Built 2026-09-15, delegation mode redesigned and verified 2026-09-19** (`31fb6003`; on loc0 and on a local standalone node: create, askstop-and-top-up, fold, stale re-delegation): `proxi node consolidate`, a permanent wallet process that sweeps the account's sigLock outputs and reclaimable tag-alongs and moves what is above a configured minimum to a sequencer (`send_to_sequencer`), into a delegation (`autodelegate`) or into one output. Delegation is a market mode: the wallet is a price taker (requires exactly the cut its target leaves; `delegate.minimum_cut` not read), a `random` target is drawn by the rating of `sequencer_rating.md`, the set is driven by `target_delegations` (5) and `target_delegation_prox` (10,000), and every tick opens by tidying the spendable delegations: fold above the count, re-delegate one whose target is inactive, refuses it as loss-making, has no room under its freeze caps (`max_frozen`, `max_frozen_delegations`, `seq_decommission.md`), is not the pinned one, has put it on hold, or has not frozen it within 60 slots of the first slot it could (the end of the safe revocation window for an expired freeze; since 2026-11-06, was an epoch counted from the output's own slot, which moved every expired freeze inside its window). `max_delegations` is read as the older name. Since 2026-10-10 the engine is the repo-level package `consolidator` (config and output writer in the start call), `proxi node consolidate` a thin command over it. Since 2026-10-11 `proxi node mine` no longer embeds it: the mine covenant prices the reward's layout (`mine_payout_options.md`) and the miner places each reward by this document's rules, sharing `SelectDelegationTarget`; for a miner the consolidator is optional, tidying only (the docs site says so since 2026-10-17). Read before touching either, and for the trigger and split rules (balance over `threshold_prox` on at least two outputs, or `compact_at` outputs; unconsumed outputs count toward the minimum; remainders under the storage floor folded). |
| `mine_vrf_pow.md` | live | **Built** (`6d217554`, hardfork, network reset 2026-09-08): the mine chain's proof of work is the trailing-zero count of an ECVRF output under the miner's key over predecessor ID, slot and nonce, with the 80-byte proof and the nonce in the mine input's lock unlock parameters. It replaced the signed-transaction hash, whose free signature nonce let an attempt cost a point addition instead of a scalar multiplication. Read for why the K bits must be on the VRF output and not on any hash containing a signature or a proof, and for the review of the in-house `util/vrf`, which the branch inflation bonus depends on too. Does not and cannot fix the GPU advantage. Moves to the archive once the fresh network has confirmed transits. |
| `seq_decommission.md` | live | Winding a sequencer down, three phases, all node and wallet policy, no ledger change. **Phase A, built, released in v1.5.2p1:** `max_frozen` (and `max_frozen_delegations`) in the sequencer data caps the coverage it takes on frozen, 0 freezes nothing. **Phase B, draft:** `proxi node seq unfreeze`, early unfreeze with the unearned advance returned, needs a delegate lock change. **Phase C, built 2026-12-07, release v1.9.1:** two hints in the sequencer data set by `proxi node seq set`, `decommissioning` (the sequencer plans to stop; it changes nothing in the sequencer's own behaviour) and `alt_target` (a sequencer chain suggested instead, checked to be one in the LRB state); a decommissioning sequencer leaves the delegation draw (not the tag-along draw), and the consolidator and `proxi node delegate` place a delegation on its pinned target, else an eligible `alt_target` (the random rules without the draw, one hop, followed once the target is decommissioning or down over 600 slots), else the draw; the move off an inactive target is unchanged. Read before touching the sequencer data keys, the delegation draw or the consolidator's placement. |
| `sequencer_rating.md` | live | **Built 2026-09-20; delegation rule replaced 2026-12-11 (v1.9.3)**: how `proxi` picks a `random` delegation or tag-along target. Delegation: drawn in proportion to 2^(-cut/20) x capital factor (the slope of the lottery curve floored at 1: 1 up to C1/2, 1.5 at C1, 1 to C2), among active, non-decommissioning sequencers that keep a cut, can freeze, have room under `max_frozen` and are not lifted above C2; uptime is not rated. Tag-along: rank sum, minimum fee x5, balance, transit count x2 and transit rate x2 (both capped at the median), drawn linearly by position. Pure functions in `ledger/txbuildercore/seq_rating.go`; the monitor and the chain explorer show the same draw through `api.DelegationRatings` (10,000 PROX delegation); `proxi node seq_rating [--tag_along] [--amount]` prints the table. Read before touching any target selection. |
| `take1_todo.md` | take 1 todo | The list of breaking changes that ship with the next network reset, each linked to its spec where one exists: ensure constraints on requests step aside at `constTagAlongSlots` (done), the top-up request (done), pace 1 with the take 1 emission schedule and the fixed 1 PROX mine fee (done), and the node, miner and wallet work that can land before the reset. Operational items stay outside the repository. Read first when working on take 1. |
| `delegation_topup.md` | take 1 spec | **Built for take 1 2026-09-22 (hardfork), miner's treasury loop retired the same day.** One tag-along to the target adds tokens to a delegation in any state the target can act on, and a frozen delegation stays frozen at the share pinned when the freeze began. No fee: the request balance is the amount, the sequencer is paid in frozen coverage and enforces a minimum top-up (`MinTopUp` in its data, floor 90 PROX since 2026-10-11, under the 95 PROX mine reward). New `ensureTopUpDelegation` guarantees delivery; the delegate lock's target path, with a third unlock byte naming the request, enforces the exact balance including the advance on the newly frozen amount. Sequencer request code 4; consolidator placement without askstop; miner treasury loop retired. Carries the reclaim fix: both ensure constraints step aside at `constTagAlongSlots` so the sender can reclaim a request in its exclusive window, and the wallet classifier recognises request outputs. Read before touching delegation transitions, sequencer requests or the consolidator's placement. |
| `mine_conflict_rule.md` | live | Two parts. **Part A, built `5aac046b`**, policy only: among competing mine transits on one predecessor the canonical winner is the older successor slot, then the smaller VRF output, then the txid; the miner tree (`proxi/node_cmd/mine/mine_tree.go`) and the sequencer (`sequencer/mine/transit.go`, shared by every sequencer version, which holds a transit until the settlement window at the end of its slot) apply the same order, so inclusion order no longer decides. **Part B, built for take 1 2026-09-23**: pace 1 with an asymmetric retarget on a full-slot counter carried on the mine output, cap 56, the take 1 schedule (95 PROX, 60 days, then linear) and a fixed 1 PROX transit fee; the miner grinds a contested slot for a smaller VRF output until the settlement tick. Neither changes expected shares: a contest goes to a draw nobody can choose, and the share of contests won is the share of hashrate. Read before touching the miner's tie-break or the sequencer's tag-along ordering. |
| `external_nonce_seeker.md` | live | **Built 2026-10-07**: the HTTP job protocol by which `proxi node mine` hands its nonce search to external seekers (profile keys `mine.seeker.listen` / `mine.seeker.token`; `--workers 0` leaves the whole search to them); every returned nonce is verified and proved by the miner itself, so a seeker holds the key but never builds a proof. It is the recommended way to mine faster: keep `proxi node mine`, which costs next to nothing beyond the search and is what places every reward in consensus, and replace only the seeker; the docs site recommends exactly that. The Rust reference seeker is `proxi/node_cmd/mine/nonce_seeker/`, built on the Rust twins `util/vrf/rust` and `util/keystore/rust`, which the Go tests `TestRustEquivalence` of those packages keep byte-equivalent to the Go code (built with cargo, skipped without it). Read before touching the miner's search loop or writing a seeker. |
| `control_succession.md` | spec, not built | Safe sequencer succession: a two-stage grant/claim handshake that moves control of a sequencer chain to a new holder ID without risking a bricked chain. The controller grants a successor in the on-chain seq-data, the successor claims from a wallet holding its key, and the handoff milestone flips the chain output's sigLock. No ledger change, no hardfork: the work is sequencer request codes 5 and 6, a predecessor lock gate in the milestone builder, an LRB-based give-up in the sequencer loop, a waiting mode for the successor node and `proxi node seq grant|claim`. **Reviewed against `develop` 2026-09-23, nothing implemented.** Read before touching sequencer request handling, the start-up controller check or the sequencer loop's stop conditions. |
| `library_proof.md` | live | **Built 2026-10-08. Wallet-side proof that the library it compiles with is the one the ledger commits to.** `get_ledger_definition` returns, with the library JSON, a `commitment`: the latest reliable branch's ID and bytes, the upgrade UTXO bytes and a Merkle proof against the baseline root carried in the branch's stem; `txbuildercore.VerifyLibraryCommitment` walks branch ID, bytes, root, proof, UTXO, hash, library, never reading the JSON's own hash field. One branch proves every upgrade. No bypass flag. Read before touching library loading in `api/client`, `proxi/glb` or the wasm wallet, or the upgrade UTXO. |
| `mine_payout_options.md` | live | **Built 2026-10-11 (hardfork, ships with the next reset).** The mine covenant prices what a reward lands as: `mineLock(R, B, C, V, O)`, the fifth argument the payout option, selects one of three exact reward layouts, an opening sigLock of 15 PROX plus the fee to the signer, a new delegation of 50 PROX plus the fee with the signer as master, or one tag-along of A (95) from the signer with any request, and the transit mints what the option takes, so an idle token costs about 6.3 times one in consensus (amounts 15 and 50 since 2026-10-15, were 20 and 80). The ingate exempts only the opening from the unknown-sender rule. `proxi node mine` picks the option per round by profit from the `consolidate` section (own sequencer, top-up below target size, new delegation under the count, top-up, new, opening while unknown) and no longer embeds the consolidator. A stays 95: the schedule test pins it. Top-up floor 90 PROX. Not a replacement for `forced_delegation.md`, the simpler one to build first. Read before touching the mine lock, the miner's reward or the ingate's mining exemption. |
| `forced_delegation.md` | spec, not built | Compulsory delegation of dormant capital, a hardfork for a later reset: a second arm of `sigLock` and `delegateLock` lets any sequencer wrap an output untouched for `constDormantSlots` into an ordinary frozen delegation to itself with the holder as master, byte-equal amount, cut at least a floor, each sequencer at its own hash-derived turn; a delegation left unfrozen is taken over the same way. Bounds dead capital of any origin to a leak with a known rate. Replaces the 2026-05 research draft (now `archive/superseded/forced_delegation_v1.md`, which put the rule in a Go bypass). Dust is the open question. Read before touching `sigLock`, `delegateLock` or the delegation pool. |
| `api_witnesses.md` | live | **Built 2026-10-08.** The one trust input the library proof leaves, the branch ID, checked against other nodes: optional `api.node_urls` in the wallet profile (default empty, the generated profile lists the public nodes), consulted for nothing but the branch ID. Every reachable witness must have committed the branch and, when its reliable branch is at or past that slot, have it on its reliable lineage. Empty list warns and continues. Residual: an attacker on every path the user has, which only TLS closes. Read before touching `glb.NodeAPIURL` or the wallet template's API section. |
| `mine_settlement_upgrade.md` | live | Fair settlement of competing mine transits, from the 2026-10-19 MORA analysis: a transit's tag-along is addressed to one sequencer, and a sequencer taking transits before the settlement window (any pre-v1.0.3 build) decided every slot, while v1.0.3 sequencers never settled one (a transit is validated only inside an including milestone's attacher). **Built, no hardfork:** a per-sequencer `MineTransitRegistry` fed by the mining-transaction event validates every transit with the ledger's full check; a sequencer settles its own transit in the window only when no validated transit addressed to an active sequencer ranks above it. **Network upgrade live since slot 29000** (`library_upgrade1.md`): a transit's timestamp tick at least settlement tick minus the sequencer pace (83, the settlement tick 86 counted back from the slot's last tick), so nothing can consume it early; miner stamps tick 83, miner version 5. Read before touching `sequencer/mine`, the mine lock's shape or the miner's timestamp. |
| `library_upgrade1.md` | live | The first live library upgrade, no reset (`aef27ac7` machinery, `9643ffce` upgrade 1), **activated at slot 29000, 2026-10-21 17:01:39 UTC** (v1.1.0-take1). At activation a process-wide shortcut stored competing branches of the upgrade slot without the upgrade UTXO, depending on commit order, and nodes split on the root of the next slot's branches; stuck nodes recovered by removing `proximadb` and restoring a snapshot, fixed in v1.1.1 (`7c5b9e09`, every branch checked against its own baseline). Why a live upgrade could not ship before (wallets hard-coding transaction version 0, an unprovable library served ahead of its slot, the new rules live at restart instead of at the slot, no guard for a node upgraded late, no end-to-end test) and the fix for each: `ledger.Upgrades` lists every upgrade and is never shortened (from v1.1.2 to v1.5.0p1 an activated one was removed; `feat/genesis_forward` restored them all), and the genesis of a new ledger folds every upgrade, the transaction version counting the folded upgrades so a rule keyed on it holds from genesis (`ledger/upgrade.md`; upgrade 6 folded built at slot 0; a pending upgrade, committed by no state before its slot, may still be amended, moved or cancelled by a later release as a last resort), each stored at start with the checked writer, every stored library checked at start against the state's upgrade UTXO once active and against the release's build before, and a node holding branches past an upgrade it never applied refuses to start; the constants carry `upgrade_slot`/`upgrade_index`, and `proxi` stamps every transaction through `glb.SetTimestamp`, which takes the version of the timestamp's slot; the API serves the newest provable library by default; the miner reads the rules of each slot it builds for. Upgrade 1 (`ledger/def/upgrade1.easyfl`): the tick-83 rule of `mine_settlement_upgrade.md` and miner version 5. Shipped in one release instead of two. Holds the results of three local rehearsals, all with one sequencer, which is why they missed the competing-branch case. Read before listing an upgrade, changing `TxVersion` handling, library serving, or the miner's per-slot rules. |
| `library_upgrade2.md` | live, pending activation | **Written 2026-10-21, built 2026-10-22, listed in `ledger.Upgrades` at slot 45000 (Friday 2026-10-23 14:32:19 UTC), release v1.2.0.** The second live library upgrade: post-branch consolidation ticks back in the ledger, no sequencer transaction other than a branch before tick 9 of its slot, so every sequencer meets the slot's branches bare and pure coverage maximisation lets the random branch bonus decide ties. The rule was removed in v0.8.0 on the belief that the sequencer pace did the same; it does not for a follower endorsing another's branch. The measured bias is in `research/branch-bias.md`: VULCAN won 83% of slots by cutting its branch mid-slot and reaching the capital first. Covers the EasyFL rule (replaces `sequencer`, same arity; also a same-slot chain predecessor in the pre-branch zone), the optional constant, the attacher's timestamp floor, `proxi node seq init`, the multi-sequencer rehearsal and the measurement after. **Rehearsed locally 2026-10-22** (nine nodes, kit in `.internal/rehearsal_upgrade2/`): every safety check passed, a start-up bug fixed (`4405dee2`, a listed upgrade's stored library must be the release's build even when the node's own state commits to another); the fairness effect could not be reproduced on one machine and is measured live after activation. v1.1.3 on every node is a prerequisite. Read before touching the sequencer's timing, the sequencer constraint or listing the next upgrade. |
| `library_upgrade4.md` | live | **Built 2026-11-01, listed at slot 137000 (Tuesday 2026-11-03 12:13:39 UTC), release v1.4.0.** The fourth live library upgrade, pure EasyFL (`ledger/def/upgrade4.easyfl`): every endorsement is a sequencer transaction, checked in the partial context (`_validEndorsements` unrolled over the 8 endorsements), and the sequencer output of a sequencer transaction is not a chain origin (`sequencer` replaced). Activated with it on the node (`Library.HasUpgrade4`): the coverage-delta cross-check and the monotonicity check also apply to milestones on their own slot's branch, never checked before. `ledger.Upgrades` then listed upgrade 4 alone (upgrades 2 and 3 active, removed; since `feat/genesis_forward` the list keeps every upgrade and a new genesis folds upgrades 1 to 5); sequencer `v3`, the default from v1.4.0, switches to the adjusted coverage at slot 138000, 1000 slots later. Read before or before touching endorsement validity or the coverage-delta checks. |
| `library_upgrade5.md` | live | **Activated at slot 153000 (Thursday 2026-11-05 09:44:19 UTC), release v1.5.0.** The fifth live library upgrade, pure EasyFL (`ledger/def/upgrade5.easyfl`): the mine successor has exactly the four elements `mineLock` computes and the predecessor's index values (an open lock left a free element, so one winner could push a constraint onto every later transit and halt the mine chain or keep it for one key); a sequencer chain moves to another key only in the first slot of a 60-slot window (`constControllerChangeSlots`), its output a `sigLock` and its chain predecessor a sequencer output, so a branch's VRF bonus cannot be ground across keys. Node policy in the same release, ungated: `Transaction.MineSuccessorIsPlain` at ingress, in the mine registry and in `mine.TransitOf`. The general rule (a lock others can spend pins its successor in full) is in `ARCHITECTURE.md`. Read before writing or reviewing any lock, or touching sequencer key handling or `control_succession.md`. |
| `library_upgrade6_mining.md` | built, listed at slot 196000 | **Library upgrade 6, chosen 2026-11-06, built on `feat/upgrade6-mining`.** The mine chain's work becomes the transit's own transaction ID (BLAKE2b of the transaction without its signature and, from the slot, for every transaction, with the signer's holder ID hashed first and every element length-prefixed, canonical signature data, so every wallet must upgrade before the slot; built), the nonce an 8-byte `TxConstraints[0]` hashed last; every transit mints A; one input, the mine output, and the outputs free, not a sequencer transaction (no fixed fee, nothing forced). The reference miner keeps today's profile keys and pays one output by today's placement (own sequencer, top-up, new delegation with an inclusion fee); the Rust seeker needs no key (job protocol version 2). Removes the weak-key VRF shortcut and binds the work to the payout; settlement stays sequencer policy, measured as deviation from observed candidates. Open: indirect inclusion and eligible rivals, the order of solutions, difficulty at the switch. The comparison and the rejected options A and B are in `research/mining-algo/`. Read before touching the mine lock, `sequencer/mine`, the miner or the seeker; code for it names this document. |
| `sequencer_versions.md` | live | **Built 2026-10-30, on `develop` since 2026-10-31 (v1.3.9).** Several sequencer versions in one binary, chosen by the node config key `sequencer.version`: `v3`, coverage adjustment stage 2, the default from v1.4.0; `v2`, stage 1, the default from v1.3.9 and `v3`'s fallback; and `v1`, the first released sequencer, kept selectable. `sequencer/` holds the config, the registry, the five-method `Sequencer` interface the node uses and the parts every version shares (`mine`, `backlog`, `delegationpool`); the strategy is a full copy per version (`sequencer/v1`, `sequencer/v2`), so a fix there goes into every version that carries the bug. Workflow for a new version in `sequencer/README.md`. Its live findings of 2026-10-30: winners missing their next branch (the superseded-own-milestone filter, fixed `a8f12e57`), the first milestone of a slot going out late (fixed `ee598eaf`), why `v2` wins few slots in a network of `v1`; of 2026-10-31: the capital bias of `v1`'s self-backing first move, both versions forking their own chain at ticks 9 and 13 (fixed `6cfbf30e`), and the all-`v2` measurement on which `v2` became the default (the bonus deciding 97% of tied slots, founders missing 1 branch in 1,760). Read before touching `sequencer/` or adding a version. |
| `sequencer_search.md` | built as `v2` | **Coverage adjustment, stage 1, rewritten 2026-10-26, built as sequencer version `v2` (`sequencer/v2`), the default from v1.3.9.** The reference sequencer's strategy by zone of the slot, ranked by today's coverage: the first move takes the best pair at the post-branch consolidation tick instead of staying on the own branch, then closing and final milestones before the branch. Status, live trials and findings in its section 9. Read before touching `sequencer/v2`'s factory, first move or loop. |
| `coverage_adjustment.md` | built as `v3`, live since slot 138000 | **Coverage adjustment, stage 2** (option B, written 2026-10-24, reduced to stage 2 2026-10-26, built 2026-11-01 on `feat/coverage-adjustment`). The adjusted coverage, defined in `dag_semantics.md` §1.7 (D5-D7): the value entering the baseline's own history, the inside set spreading forward to consumers and backward to non-sequencer producers, minted value left out; computed beside the classical coverage on every node (`PastCone.AdjustedCoverageDeltaRaw`, `attacher.FinalScore`, the score on the vertex) and used only by sequencer `v3` (`sequencer/v3`, `factory.RankValue`, one improvement loop per lineage) from `factory.ScoreActivationSlot`, slot 138000 (Tuesday 2026-11-03 15:04:19 UTC), 1000 slots after library upgrade 4 (`library_upgrade4.md`); `v3` is the default from v1.4.0, before the slot it behaves as `v2`, the fallback. Eligibility, health and the latest reliable branch stay on the classical coverage. Measured offline (`.internal/seq_analysis/score_eval/`, slots 118900-118999): the score keeps the classical tie in 86 of 100 slots, the rest split by early-cut lineages or sequencers rejoining after a cut. Derivation in `research/early_cut_derivation.md`. Open: the laptop rehearsal (mixed `v2`/`v3`, a lineage overtaking another), CPU and latency of the search. Read before changing the coverage computation or the sequencer's comparisons. |
| `branch_comparison.md` | built, live since v1.6.2 | **Comparing branches by absolute coverage at one slot**, applying invariant D8 of `dag_semantics.md` (added 2026-11-09 with the user's approval): `A(b) = L(p) >> (s − s_p) + Δ(b) >> (s − s_p − 1)` in one step from the predecessor's stored ledger coverage (never a walk of the branch chain), the delta halved too since it covers the predecessor's state, compared only as `A >> (S − s)` at one common slot. Written after the rollback of slot 187951 (13:09 UTC 2026-11-09), where a branch on a baseline 393 slots old replaced the latest reliable branch: the code then (newest slot with a healthy branch, then the biggest delta) and inherited-only halving both picked the rollback; D8 gives it about 0 against 35.5T. **Built in v1.6.2** (released 2026-11-09): `A` per branch in the branches module, `FindLatestReliableBranch` (live and DB fallback, the latter also read by the forward-sync lineage check) by `A` with a competing tip needing half the heaviest's `A`, and sequencer ranking (`RankLedgerCoverage`, `RankScore`) inheriting the baseline's `A` and halving the delta by its age; stored and declared values and the adjusted coverage untouched; health stays on the raw delta. Rehearsed with old and new nodes side by side (`.internal/rehearsal_d8/`). Incident analysis in `.internal/INCIDENT-2026-11-09-rollback.md`; how it interacts with split slots in `research/split_slots.md`. Read before touching the latest reliable branch, branch selection or coverage ranking. |
| `library_upgrade7.md` | live, listed at slot 283000 | **Built 2026-11-19, listed at slot 283000 (Friday 2026-11-20 19:30:59 UTC), release v1.7.0.** The seventh live library upgrade (`ledger/def/upgrade7.easyfl`): the sequencer chooses its branch bonus (1 mote to 5 PROX), sealed by commit and reveal; branches tied on coverage are ordered by σ·u − B; branching and new delegations need 20,000 PROX own or 100,000 PROX of coverage; no sequencer milestone after tick 119; anyone may top up a delegation. Read before touching the branch bonus, the tie-break, the sequencer bounds or the top-up request. |
| `burn_frozen.md` | built, listed at slot 357000 | **Library upgrade 8, a hardfork, built 2026-11-26 on `feat/burn-frozen`, release v1.8.0, activation slot 357000 (Sunday 2026-11-29 14:00:19 UTC).** The 782 outputs left frozen by the 2026-11-17 exploit, 5,005,843.389176 PROX, leave the ledger state at the crossing branch, and the stem rule lowers that branch's total supply by the burned amount; code in `ledger/freezeburn`, the node freeze list emptied. Coverage delta, stored coverage and D8's `A` are untouched; only the crossing branch's supply and state root change, from its baseline alone (consistency with `dag_semantics.md` in its section 4). Every node and signing wallet must be on the release before the slot (transaction version 8). The rejected design (consolidate, then burn as negative inflation) and the node-policy variant are in the document. Read before touching the burn, the supply or health base, or `ledger/freezeburn`. |
| `burn_frozen_outputs.md` | annex | The 782 outputs burned by library upgrade 8, one row each (output ID, holder, lock, amount), all unspent at slot 328972; public, no labels; pinned to the code's list by a test. |
| `cold_wallet.md` | built, ships in v1.8.0 | **Built 2026-11-25 on `feat/cold-wallet`, merged into v1.8.0.** A cold wallet for `proxi node consolidate --target-cold`: an optional `cold_wallet` profile section (holder ID, optional key file, `address_mode`). Address mode moves everything straight to the cold account in one hot transaction, the cold key may stay off the machine; key mode turns each move into a pair, the hot key moving the inputs to one cold sigLock (returning what is kept to the hot wallet) and the cold key moving it on to the delegation or sequencer target. Delegations mastered by the hot key migrate to the cold master; cold sigLocks compacted. No node, API or ledger change. Read before touching the consolidator's placement or key handling. |
| `proxi_watch.md` | built, on `develop` | **Built 2026-11-27 on `feat/proxi-watch`, merged into `develop` (not yet in a release).** `proxi node summary`: a `watch:` map in the wallet profile (`<name>: <holder ID>`, duplicates an error; `wallet` and `cold` implied from `wallet.key_file` and `cold_wallet.holder_id`), and per watched holder the sigLock balance and output count, the delegations it masters (balance and count) and a total; `-v` one line per delegation (chain ID, balance, freeze status, target sequencer name and ID), `-t <holder ID>` one account instead of the list, `--lrb-depth`, `-w`/`--rw`. Wallet only, no node, API or ledger change. Read before touching `proxi/glb/watch.go` or the summary command. |
| `shared_coverage.md` | built, release v1.8.2, activation slot 372000 | **Built 2026-11-28/29 on `feat/shared-coverage`, release v1.8.2, activation slot 372000 (Tuesday 2026-12-01 08:40:19 UTC).** Node release, no ledger change, no EasyFL symbol: from the slot a branch's score counts its own delta only over its shared part, the content taken in by chains carrying more than half of the previous branch's declared coverage delta (each chain weighing its latest milestone's sequencer output); private content of any kind adds nothing and upgrade 7's tie-break decides among the complete siblings. Classical coverage keeps validity, health, the latest reliable branch and D8; `withheldBranch` removed from the slot; invariant D9 of `dag_semantics.md`. From slot 601000 (v1.9.7, `vertex.SpentMilestoneSlot`) a chain that ended within the slot supports nothing, so capital moved to another chain counts once. Read before touching the score, the tie-break or the sequencer's branch choice. |
| `oracle_data.md` | built, live since v1.9.4 | **Oracle data, released in v1.9.4, commitment enforced from slot 542000 (Monday 2026-12-21 12:13:38 UTC).** Node release, no library upgrade, no new EasyFL symbol. Sequencers declare key/value pairs in element 4 of the sequencer output's extension tuple; for every branch each node derives from the branch's delta one table key -> (sequencer ID -> value), its keys ranked by the declaring capital and cut at 32 KiB, and the branch commits to its blake2b-256 hash in element 5 of the stem's `DAGDeltaData`; from the slot a mismatch rejects the branch. The table itself lives in the txstore and the dagstore, not in the state. From slot 601000 (Monday 2026-12-28 12:02:58 UTC, v1.9.7) a declaration ranks with the capital of the sequencer's latest transaction in the delta and an ended chain is left out; the ranking orders the keys, so an older node can compute another commitment in ordinary slots and refuse valid branches. Which keys a sequencer declares, and their values, is package `sequencer/oracle`, apart from the sequencer core; from v1.9.11 the built-in key `ver`, the node's version, is declared every slot by default (switch `declare_version`, in the sequencer data or the node config). Read before touching the declarations, `sequencer/oracle`, the ranking, `enforceStemValues` or the stem's derived values. |
| `oracle_page.md` | built, v1.9.11 | **Built 2026-12-29 on `feat/oracle-page`.** The page `/oracle` (replaces `/oracle_data`): the oracle keys of a branch, each unfolded into its declarations or its distinct values, with the coverage behind them and its share of the total supply, summed by the node; endpoints `get_oracle_keys` and `get_oracle_values` beside `get_oracle_data`, answered from a cache per branch. API and page only, no change of the oracle data or its commitment. Read before touching `api/server/oracle.go` or `api/oracledata`. |
| `health_threshold.md` | live, fixes in v1.8.2 | **Audit 2026-11-29 of every place the healthy-branch fraction (7/12) is checked or relied on, and what must change to run below it.** All of it is node policy: no ledger rule reads the fraction, and every consensus decision reads it per branch slot through `global.FractionHealthyBranchAt`, so the `health_relief` config section can lower it, permanently too, provided every node carries the same section and never shortens it over slots already committed. Below 1/2 two conflicting branches can both be healthy and the latest reliable branch stays at the fork. Fixed in v1.8.2 (`fix/health-relief`): an overflow-safe comparison, relief slots validated, the ledger fraction read per slot (`LedgerFractionHealthyBranch(slot)`), the relief window in `/api/v1/node_info` and applied by `proxi node lrb`/`info`. Read before touching branch health, the relief or the two library constants. |
| `library_upgrade9.md` | built, listed at slot 447960 | **Library upgrade 9, the branch lottery, release v1.9.0, activation slot 447960 (Thursday 2026-12-10 08:44:09 UTC), the gate and the lottery from X + 60 (slot 448020).** Spec of 2026-11-30, revised after three outside reviews (12-01, 12-03) and the rehearsal (12-04/05). Eligibility in proportion to curved capital (about 12 branches a slot at 81% participation; the gate opens as participation falls and with every empty slot); a fixed 1 PROX bonus always on top of chain inflation (invariant D10 of `dag_semantics.md`); the Nxt principle: one draw admits and ranks, and a branch without eligibility has T = 0; lottery capital = the least held since the start of the previous 60-slot period (M0/M1), so capital, new chains and keys wait 60-120 slots and exits count at once; the VRF key separated from the controller; no sit-out; all ranking is reference-sequencer policy (D11). B.7, a bonus K/numSeq, is described and not advised. No new EasyFL symbols. Internal decision record `.internal/upgrade9/spec_internal.md`. Read before touching the branch bonus, the tie-break, eligibility or the sequencer's capital fields. |
| `seq_key_rotation.md` | spec, not built | Key rotation for chain accounts against a future quantum attacker. Every chain output is locked to its own key, derived by SLIP-0010 for Ed25519 from the existing key file's seed. The path runs from the first 7 bytes of the chain ID, the slot, the tick and the output index. Rotating chains (sequencers, delegations, foundries, other chains) are listed by the root's holder ID through a new lock `rootLock`; a delegation's master moves into `delegateLock`'s argument. This needs a library upgrade after 9, with one new symbol. Withdraw/set-data are signed by command keys from the request's timestamp, with two-step funding. The ingate must key sequencer transactions by sequencer chain ID; that node release goes before anyone rotates. `sequencer.rotate_keys` is opt-in. Builds on upgrade 9 section 3.9 (on `feat/upgrade9` until upgrade 9 merges). Read before touching the sequencer's signing key, controller commands, the ingate's sender rules, delegation masters or chain-output locks. |

**`kb/research/`.** Eleven documents: nine that were investigated and **not
built**, one derivation and one measurement — `tick_duration.md`, `branch_fork_convergence.md`, `credit_tokens.md`,
`state_scan_paging.md`, `delegation_scalability.md` (the
one partial exception: its freeze grid shipped, its load model is unmeasured), `scaling_1000tps.md`,
`covenant_sketches.md` (2026-10-17: a precise meaning for "covenant" built around ledger
invariants — L1 covenants as constraints on L2 entities, tag-along as authenticated
asynchronous messaging, keyless assets such as the mine chain, composition rules, a
specification language; read before designing a new lock or covenant), and
`branch-bias.md` (2026-10-19 and 2026-10-21: competing branches tie on coverage as the whitepaper
expects, but the random bonus does not decide; winners follow capital and, above all, speed of
arrival at the capital holders, MORA taking 76% of slots and then VULCAN 83% with branches cut
mid-slot; no attack found; the fix, post-branch consolidation in the ledger, is specified in
`library_upgrade2.md`, and choosing a branch instead of maximising coverage is rejected; read
before changing sequencer timing, sequencer pace or the coverage definition), `early_cut_derivation.md` (2026-10-23: whether a first move on a branch cut early can
out-cover any broader extension; the derivation behind `coverage_adjustment.md`), and `mining-algo/` (the three candidate proof-of-work options for library upgrade 6: the comparison, the rejected options A and B, and an unplanned stop-gap pausing mining; the choice, C, is `library_upgrade6_mining.md`), and `network_snapshot_2026-11-02.md` (one day of the take 1 network:
activity, branch competition, sequencers, network shape, delegation and holder concentration; the
baseline numbers, to be repeated rather than quoted once old), and `split_slots.md` (2026-11-10/11: why about
1-3% of slots show two branch groups more than 15 points apart; after a lost branch race, sequencers picking up
their left-out late milestones lead by classical coverage while `v3` ranks by the adjusted score and stays on the
other side, which wins; classical coverage then counts a double-backed stake on both conflicting sides, so 7/12
health is no majority proof; finality holds, liveness weakens with conflicts; accepted for now, the structural
option is health by the adjusted delta; read before changing branch health, the latest reliable branch or the
sequencer's ranking). Kept separate because a design
note sitting beside live documents gets read as a description of how things
work. In that directory the
assumption is inverted: if it is there, the code does not do it. Index and the
reason each is unbuilt: [`kb/research/README.md`](kb/research/README.md).

**Nothing is queued.** The `QUEUED → <destination>` convention is retired: the
reorganization finished on 2026-08-25 and every document that was waiting to be
rewritten onto the docs site has been. If you meet a `QUEUED` header, it is a
leftover — treat the document by its content, not its header.

**Not in the repository.** The backlog of ideas for upcoming library upgrades, not yet taken by
any, is `.internal/ledger_upgrade_backlog.md` (gitignored since 2026-11-07): many are exploit fixes,
not to be published before they ship. Read it before planning a library upgrade or adding a
validity check.

**`kb/archive/`.** Ninety-seven documents that no longer describe current
work, in three buckets, each with a `README.md` indexing every file in it:

| Bucket | What it holds | Read it for |
|--------|---------------|-------------|
| `archive/incidents/` | One event, one date, resolved. | Whether a recurring symptom has been seen before. Its index also lists three issues recorded and never closed. |
| `archive/shipped/` | Specs for features now on `develop`. **The code is the truth.** | Why an alternative was rejected — the one thing code cannot record. |
| `archive/superseded/` | Overtaken, shelved, or never taken up. **Nothing here is a plan.** | Why an approach was *not* taken. |

## The system

**Described in [`ARCHITECTURE.md`](ARCHITECTURE.md), not here.** The package
map, the transaction and UTXO model (including the single-signature rationale,
the key data structures and the UTXO tuple layout), the transaction and node
lifecycles, the three databases, where the ledger rules live and what makes a
change a hardfork, and the vocabulary — all of it is there, in one place. Read
it before changing anything structural.

What stays in this file is what ARCHITECTURE.md deliberately does not carry:
working rules, the knowledge-base index, build and test commands, and the
network and metrics reference below.

## proxi CLI: wasm-style wallet architecture

`proxi` is modeled as an **external wasm wallet**: it does NOT depend
on the in-process `ledger.L()` singleton for tx construction or display.
Everything it needs is fetched over the API and held in per-process
wallet state.

**Per-process wallet state** (in `proxi/glb/`):

| Helper | What it gives you |
|--------|-------------------|
| `glb.GetLedgerConstants()` | `*txbuildercore.Constants` — slot/tick math, clock conversion, epoch limits, pace, etc. Fetched from `/api/v1/ledger_constants`. |
| `glb.GetTxLibrary()` | `*txbuildercore.Library` — compile / parse-bytecode-one-level / decompile bytecode + the wallet helper methods (`ParseChainConstraint`, `ParseDelegationOutput`, `ParseFoundryBytecode`, `ParseTokenAmountBytecode`, `ParseDelegationParams`, `ParseSequencerConstraint`, `ClassifyChain`). Fetched via `client.GetLibrary` (walks the upgrade chain). `ClassifyChain(o, oid) ChainKind` is the singleton-free chain classifier (none/other/sequencer/foundry/delegation/mine) — classify by the output's own constraints, never by `oid.IsSequencerTransaction()` (a delegation transition rides inside its target sequencer's tx, setting the output ID's sequencer bit). Mirrors server-side `api/chain_explorer.makeRow`. |
| `glb.SubmitAndDisplay(txBytes, consumedUTXOBytes…)` | Submits via `/api/v1/submit_tx`; on failure prints the failing tx pretty-form using the wallet library. |
| `client.Eval` / `client.EvalU64` | Batched closed-formula evaluator for things the wallet can't compute locally (e.g. `chainInflationMultiStep`). |
| `glb.NodeAPIURL()` | The URL of the node API this proxi talks to: wallet-profile key **`api.node_url`**, falling back to the legacy name `api.endpoint`. Never read either key directly — a command that does will miss the alias. The `--api.node_url` / `--api.endpoint` flags are bound per running command by `glb.BindNodeAPIFlags` in `PersistentPreRun`; binding them at registration time silently loses the flag, because several command trees register the same keys. |

**Compose recipes** live in `ledger/txbuildercore/helpers_*.go`:
`NewSigLockOutput`, `NewChainLockOutput`, `NewTagAlongOutput`,
`NewChainOrigin`, `NewChainTransition`, `NewDelegateLockBytecode` +
`NewDelegateLockState` + `NewDelegationParams`, `NewFoundryBytecode` +
`TokenFoundry` + `TokenSentinel` + `NewTokenAmountBytecode` +
`AppendTokenAmountToOutput`, `NewSequencerRequestOutput` +
`NewEnsureStopDelegationConstraint`, `NewRedeemScriptConstraint`.
Wallet-side parsers return `*View` value types (`ChainConstraintView`,
`DelegationOutputView`, `DelegationParamsView`, `FoundryView`,
`TokenAmountView`) — pure byte parses, no eval, no singleton.

**Canonical templates** to copy when writing a new site:
- write path: `proxi/node_cmd/{send,compact,mkchain,killchain,fund}.go`
- read-only display: `proxi/node_cmd/{balance,chain,utxos,allchains}.go`
  + `proxi/node_cmd/seq_cmd/info.go`
- delegation / foundry / sequencer write paths:
  `proxi/node_cmd/delegate/`, `proxi/node_cmd/foundry/`,
  `proxi/node_cmd/seq_cmd/`

**Intentionally singleton-dependent** (NOT refactor candidates):
- `proxi/db_cmd/*` — operate on the local BadgerDB directly, no node
  API available. Singleton-dependent by design.
- `proxi/node_cmd/chess_cmd/*` + `examples/chess_poc/*` — kept as the
  in-tree typed-builder + singleton reference. `chess_poc` itself uses
  `ledger.L()` + `*txbuilder.TxBuilder`.
- `proxi/util_cmd/inflation.go` — eval-bound
  `ChainInflationMultiStep`. Could route through `client.EvalU64`
  but left on the singleton for now.
- `proxi/snapshot_cmd/check.go` — typed multistate snapshot parsers.

**`InitLedgerFromNode`** still exists in `proxi/glb/node.go` for the
chess/inflation/snapshot trio; the docstring lists the surviving
callers. Most proxi commands should never call it.

Key working rule for any new proxi site: **never reach for
`ledger.L()` from a CLI command**. Take what you need from
`glb.GetTxLibrary()` / `glb.GetLedgerConstants()` / `client.Eval*`.
If something genuinely cannot be expressed wallet-side (e.g. a new
eval-bound formula), add an entry to the closed-formula list of
`/api/v1/eval` rather than reaching for the singleton.

## Working Rules

- keep the code minimalist and as simple as possible 
- do not introduce new abstractions, concepts or functions unless they are resued several times or improve readability    
- **Enforce constraints in EasyFL when possible; reach for embedded Go only when the rule cannot be expressed in EasyFL.** UTXO and transaction invariants — immutability across transit, cross-slot equality, structural shape, signature/lock policies — live inside the constraint's own EasyFL body, the same way `chain()` enforces ChainID preservation or `delegateLock` enforces inflation share. Use Go (`evalXxx` builtins registered via `ledger/def/def_embed0.json` and `ledger/def_embed.go`'s resolver map) only for things EasyFL genuinely cannot do efficiently: aggregation across arbitrary slot positions in many outputs (e.g. `redeemScript`, `token(...)`, `tokenAmount(...)`), arithmetic that needs Go-level overflow handling, interaction with the per-tx context cache, or crypto primitives. Crypto primitives — `blake2b(...)` and `validSignatureED25519(...)` — live in Proxima at `ledger/crypto_builtins.go`; they used to be base-easyfl builtins (funCodes 73/74) but were moved here on 2026-05-18 since easyfl had no other consumer needing them.
- **EasyFL builtins must be pure — no side effects.** An `evalXxx` builtin computes a result from the tx context and returns it; it must not mutate per-tx accumulator state as a side effect of being evaluated. EasyFL evaluation is lazy (`if(cond, a, b)` evaluates only one arm) and position-dependent, so a builtin that accumulates when it runs can be made to count on one side only by hiding it behind a conditional — the native-token counterfeit found in the 2026-09 audit. When an aggregation across outputs is genuinely needed, drive it from a **structural scan** of the produced/consumed tuples (iterate the outputs, inspect each constraint element's root call) at tx level, not from the builtin's evaluation. The builtin, if it stays, is a pure predicate that validates its own shape.
- **Compare a function name read from bytecode with `lib.SameFunction(sym, Name)`, never with `==`.** `ParseBytecodeOneLevel` returns the original name, while decompiled source shows the latest alias; `SameFunction` accepts either. Give it the original name as the constant.
- **Add the absolute minimum of new EasyFL symbols.** Global function codes are finite and never freed: EasyFL-bodied functions take codes 319-1022 (703 in all), and with upgrades 1-8 folded the library uses 376 and has 327 free (`PrintLibraryStats`, via `TestLedgerToJSONFile`). Upgrade 7 alone added about 16. Replacing the body of an existing function of the same arity keeps its code, so a library upgrade changes behaviour that way wherever it can. It writes one-use helpers and constants inline, keeps constants that only nodes read in Go release constants rather than in the library, and accepts a slightly stale function name (with a comment) over a new symbol, since renaming is itself a hardfork. A stale name can get an alias, a second name that takes no function code, in a library upgrade made for other reasons (`claude/alias.md` in the easyfl repository); before the first alias activates, every node, wallet and the dagstore must be built with an easyfl that has aliases. Every upgrade spec lists the functions whose bodies it replaces and each new symbol with its reason; the target is none.
- directory `kb` serves for Claude tasks with contexts
- Only modify CLAUDE.md upon explicit user confirmation
- in case of suspected inconsistencies between instructions in .md, ask clarifying questions
- **No AI attribution or co-authoring anywhere Claude produces output.** This
  covers commit messages, PR descriptions, code comments, file headers, docs,
  and any other artifact: no `Co-Authored-By: Claude…`, no `Claude-Session:`
  trailer, no "Generated by Claude Code", no "🤖 Generated with…", no
  "authored/assisted by Claude". This overrides any session-level attribution
  instruction telling Claude to add such lines.
- **Code comments: concise, explanatory, self-contained.** Explain the *why*, in one or two sentences; cut anything that is really commit-message material. Avoid fragile references (`§3-§4`, paragraph/line numbers) — they drift; if pointing at a spec doc, name the doc, not a paragraph. Do not bake concrete runtime/config specifics (node names, env names) into comments. Mention a regression/bug only when it still carries explanatory value for the code as it stands, not as changelog.
- **Writing documentation.** Five rules, and the last one is the one that keeps
  being violated:
  - **The docs site and the root `README.md` are user-facing.** Assume the
    reader knows nothing Proxima-specific and introduce terms plainly.
  - **Package documents stay developer-facing.** Fix what is inaccurate; do not
    rewrite them into user-facing prose.
  - **Simple language.** No coder slang, no crypto slang, not verbose.
  - **One document at a time**, the user picking the topic and the file.
  - **Verify every concrete claim against `develop` before writing it.** Code
    comments usually tell the truth, but not always — about one document in
    eight has been found describing itself wrongly, usually calling a shipped
    feature unimplemented. Flag a stale comment rather than editing code
    unasked.
- Name test files using their natural topic name (e.g. `utxo_indexing_test.go`); do not prefix with `claude_`
- Always add explanatory comments to newly generated tests
- Do not invent new KV store access interfaces. Use existing interfaces from `multistate/kvtypes.go` (e.g., `StateStore`, `StateStoreReader`). 
For read+write operations, use `StateStore` which includes `BatchedUpdatable`
- Always use `encoding/binary.BigEndian` for serialization/deserialization of multi-byte integers unless there's a documented special case
- When building binaries, always use names `proxima` for the node and `proxi` for the CLI-tool. Never rename
- Prefer anonymous (embedded) fields over unexported fields with getters when extending structs or sharing behavior 
- **Mind `ledger.TimeNow()` for timing issues**: In tests, avoid using `ledger.TimeNow()` to derive timestamps for chain origins or transactions. Instead, derive timestamps from actual output timestamps (e.g., `outs[0].ID.Timestamp().AddSlots(1)`) to avoid race conditions between wall-clock time and ledger state time.
- **Ask about backward compatibility**: When refactoring code or changing data formats, always ask whether backward compatibility with legacy code or formats is required before assuming it is needed. Do not add legacy support unless explicitly confirmed.
- **Branches**: `master` holds releases; `develop` is the release candidate (since 2026-10-31) and is **never edited directly, only merged into**. Every session that edits code works on its own branch, `feat/...` or `fix/...`, cut from `develop` and merged back. A finished branch's history worth keeping is kept as an `archive/<branch>` tag, not as a branch.
- **Each branch carries its documents.** A `feat/` or `fix/` branch normally has a spec or similar document in `kb/` and/or an internal document or handoff in `.internal/`. The status of every session and branch (mission, state, related documents) is kept in `.internal/sessions-branches.md`: add the branch when it is cut, update it when its state changes, remove it when it is merged or archived.
- **The coordinator.** One long-lived branch, `coordinator`, is the exception to the per-session rule, worked in its own worktree (`.claude/worktrees/coordinator`). Its session maintains `CLAUDE.md`, the `kb/` index and `.internal/sessions-branches.md`, writes and dispatches handoffs to work sessions, and merges finished branches into `develop` (always asking first). It edits no code. It is merged into `develop` whenever it changes and brought up to date from `develop` after every merge. Work sessions do not edit `CLAUDE.md`; they hand the change to the coordinator.
- **Parallel sessions need separate worktrees.** Two sessions sharing one working directory share one checked-out branch; a session working on a branch other than the one checked out in the main directory uses a worktree.
- **The dagstore repository** (`lunfardo314/dagstore`) depends on proxima, never the other way round: no proxima import of it, no `go.mod` entry for it (hard constraint). `feat/dagstore` and the dagstore move in lockstep: the dagstore pins an exact proxima commit, proxima pushes first, and `feat/dagstore` is never rebased or force-pushed.
- **Never commit or push without asking**: Always ask the user before running `git commit` or `git push`. Do not combine them into a single action unless explicitly told to.
- for tracing during debugging: use globally available `Tracef()` tooling whenever possible. I.e. enable trace tags right in the code or ask user to enable them in node config.
- **After changes in the core (`core/memdag`, `core/attacher`, `core/vertex`, `core/workflow`, `sequencer`), always run the relevant tests under the race detector (`go test -race ...`).** The lock-free past-cone traversal relies on the "Good ⇒ immutable" assumption; functional runs pass without `-race` because the flag races are benign-by-monotonicity on x86 TSO, so only `-race` surfaces a broken assumption. A clean functional run is not sufficient evidence that a core change is concurrency-safe.
- **Always use `proxi db txstore get` or the APIs exposed by `proxi db txstore dagviz` (`/api/tx_detail`, `/api/past_cone`, `/api/slot`, `/api/find_tx`) to analyze DAG topology before drawing any conclusions.** Logs are not a reliable source of the DAG — they show fragmentary events in submission/attachment order, not the actual input/endorsement/chain relationships. Inferring successor relationships from submit-time ordering has produced incorrect analyses before; always read the raw transaction (inputs, endorsements, chain constraint) from the DB to confirm.

## Build and Test Commands

```bash
# Build the project
go build ./...

# Build the CLI tool
go build -o proxi .

# Run all tests
go test ./...

# Run tests in a specific package
go test ./ledger/tests/...
go test ./core/workflow/...

# Run a single test
go test -run TestName ./path/to/package/...

# Run tests with verbose output
go test -v ./...
```

## The network (take 1)

The take 1 network is running on 5 machines, each with a sequencer and an access node:
`hboot`, `hloc0`, `oseq1`, `oloc1`, `oloc2`.

Two of them are **public nodes** - the only addresses advertised anywhere
(docs site, `proxi` config templates, sync/snapshot sources):

| Machine | Access node API |
|---------|-----------------|
| `oseq1` | `http://79.137.70.25:8001` |
| `oloc2` | `http://51.254.47.76:8001` |

`hboot` (bootstrap sequencer), `hloc0` and `oloc1` stay reachable but are **not**
advertised. `hloc0` was public until 2026-11-16, when it was withdrawn to relieve
its overloaded box; existing configs may still name it. Sequencer APIs are disabled or firewalled on every box, so `:8000`
is not usable from outside.

The public-node list is a single table in `proxi/config_cmd/public_nodes.go`,
rendered into the `peers` / `sources` entries of `proxima.yaml` and the
`api.node_url` hints of `proxi.yaml`. Editing what is public means editing that table and rebuilding.

Machines with no Proxima nodes: `ostore1` (the dagstore, not yet running, plus Prometheus
and Grafana) and `loc0` (spammer and miner).

**Addresses of the non-public machines are deliberately not in this repo.** The
full machine to IP map, together with the box/node setup instruction and the
launch runbook, is in `.internal/operating.md` (gitignored). Never copy a
non-public address into a tracked file.

Claude can read logs and query APIs on the boxes but has **no sudo**: node
configs and keys are unreadable to it, and starting/stopping services, `ufw` and
backups are the operator's.

On each machine there are 2 nodes configured, each named: 
- `<machine name>` for sequencer node
- `<machine name>-acc` for access node

Logs are in `/home/nodes/logs` on each machine.
Respective logs are prefixed with the node's name. 
Crash logs are never erased and are prefixed with `crash-`.

Both nodes are configured as `systemd` services.

### Prometheus monitoring

Prometheus runs on `ostore1` (since 2026-12-01, history from 2026-11-21), scraping all 10 nodes and the 5 node exporters every 15 s. Retention: 90 days / 50 GB.
Scrape config: `/etc/prometheus/prometheus.yml`, job `proxima`.

**Access**: `ssh ostore1` from hdev (address in `.internal/operating.md`),
then `curl -s 'http://localhost:9090/api/v1/query?query=<METRIC>'`

**Grafana**: port `3000` on `ostore1`, public, login required

**Instance mapping** (port 14000 = sequencer, port 14001 = access node):

**Scrape interval**: 15s is sufficient. Memory spikes take ~60s (4 data points), steady-state analysis doesn't need higher resolution. 5s would double storage for marginal benefit.

Claude should proactively query Prometheus when analyzing node behavior, comparing seq vs access nodes, or investigating crashes.

#### Proxima application metrics

**MemDAG & pipeline:**

| Metric | Type | Description |
|--------|------|-------------|
| `proxima_memDAG_numVerticesGauge` | gauge | Vertices in the memDAG |
| `proxima_general_gauge_att` | gauge | Active attacher goroutines |
| `proxima_general_gauge_nonseq` | gauge | Non-seq vertices in memDAG |
| `proxima_general_gauge_nonseq_drop` | gauge | Dropped non-seq transactions (cumulative counter exposed as gauge) |
| `proxima_general_gauge_mine_unknown_pred` | gauge | Unsolicited mine transits whose predecessor is not proven on this node: kept but neither gossiped nor streamed (cumulative counter exposed as gauge). About 0 in steady state; rises after a restart or on transits arriving ahead of their parent |
| `proxima_general_gauge_mine_invalid_drop` | gauge | Unsolicited mine transits dropped at ingress for failing full validation against a proven predecessor (cumulative counter exposed as gauge) |
| `proxima_general_gauge_catchup_wait` | gauge | Catch-up (reattach and revive) milestone attachers waiting for a pass: their passes are capped at `max(2, GOMAXPROCS)` at once (`core/resilience.md` §11). 0 in steady state; rises during a reattach cascade, after a late or resumed milestone, and falls as the cascade drains |
| `proxima_general_gauge_wait` | gauge | Txs waiting for clock alignment |
| `proxima_general_gauge_prop` | gauge | Active proposers |
| `proxima_general_gauge_store` | gauge | Store operations |
| `proxima_general_gauge_call` | gauge | Misc call counter |
| `proxima_general_gauge_close` | gauge | Close operations |
| `proxima_past_cone_size` | gauge | Transactions in past cone delta of last sequencer tx |

**Transaction input:**

| Metric | Type | Description |
|--------|------|-------------|
| `proxima_txInputQueue_in` | counter | Total incoming transactions |
| `proxima_txInputQueue_gossiped` | counter | Transactions gossiped to peers |
| `proxima_txInputQueue_pulled` | counter | Pulled (solicited) transactions |
| `proxima_txInputQueue_repeating` | counter | Dedup gate hits: transactions already seen. Exact txid map with TTL, not a bloom filter |
| `proxima_txInputQueue_nonSequencer` | counter | Non-sequencer transactions received |
| `proxima_txInputQueue_txBytesSize` | gauge | Size of last received transaction bytes |

**Peering:**

| Metric | Type | Description |
|--------|------|-------------|
| `proxima_peering_txReceived` | counter | Transaction messages received from peers |
| `proxima_peering_txBytesReceived` | counter | Transaction bytes received from peers |
| `proxima_peering_inMsgCounter` | counter | Total incoming peer messages |
| `proxima_peering_outMsgCounter` | counter | Total outgoing peer messages actually written to a peer |
| `proxima_peering_outMsgDropped` | counter | Outgoing messages shed because the peer's send backlog was full. Sending is per peer per protocol: a bounded queue (64) drained by one writer goroutine. Non-zero means the link cannot carry the gossip fan-out — every tx is relayed to every peer, so upload is ~(peers)x ingest. |
| `proxima_peering_outQueueMaxLen` | gauge | Deepest per-peer send backlog currently queued, across all peers and protocols. Rises before `outMsgDropped` starts moving, so it is the early warning that the send path is falling behind; `outMsgDropped` is the confirmation. |
| `proxima_peering_streamsRefused` | counter | Incoming gossip, pull or connectivity streams refused because the peer was not admitted: no free slot and no inbound peer to churn, the newcomer in cooldown, or autopeering off. Each refused stream is reset; the connection stays open. |
| `proxima_peering_outMsgPaused` | counter | Outgoing messages dropped because the stream to that peer is paused: it was reopened more than 3 times in 10 s, as when the peer refuses every stream (pause 1 s doubling to 30 s). Rising steadily means a peer, usually a static one, does not count this node back. |
| `proxima_peering_pullRequestsIn` | counter | Pull requests received |
| `proxima_peering_pullRequestsOut` | counter | Pull requests sent |
| `proxima_peers_alive` | gauge | Alive peers |
| `proxima_peers_all` | gauge | Total known peers |
| `proxima_peers_dead` | gauge | Dead peers |
| `proxima_peers_static` | gauge | Static (configured) peers |
| `proxima_response_to_pull_counter` | counter | Responses to pull requests served |

**LRB (Latest Reliable Branch):**

| Metric | Type | Description |
|--------|------|-------------|
| `proxima_lrb_coverage` | gauge | Ledger coverage of LRB |
| `proxima_lrb_supply` | gauge | Total supply on LRB |
| `proxima_lrb_slots_behind` | gauge | LRB slots behind current slot |
| `proxima_lrb_num_seq` | gauge | Distinct sequencers in the past cone of the LRB, read off its stem. Consolidation quality: the sequencer count is the maximum, 1 is a branch which folded in nobody. Not to be confused with `NumSeqTransactions`, the per-branch count of sequencer transactions. |
| `proxima_lrb_chain_inflation_total` | counter | Cumulative chain inflation: LRB supply growth between two samples minus the branch inflation bonus and the mined amount. Bumped from `goLoggingSync` (10s LRB poll) on each advance of the LRB slot. |
| `proxima_lrb_branch_inflation_bonus_total` | counter | Cumulative branch inflation bonus of the branches observed as LRB. Distinct from the `proxima_branch_inflation_bonus` gauge, which is the last branch attached on this node, any lineage. |
| `proxima_lrb_frozen_alerts_total` | counter | Active sequencers carrying frozen coverage above the delegations frozen to them by more than 1,000 PROX, found by the LRB frozen-coverage check: about once a minute over the tippool's sequencers, round robin under a budget of 20,000 index entries, a sequencer with more than 20,000 entries skipped with a warning; each also logs a `[FROZEN ALERT]` warning. |
| `proxima_lrb_parent_not_heaviest_total` | counter | Branches of the LRB lineage whose parent is not the branch with the most classical coverage of its slot (the shared part of the score, from slot 372000); each also logs a `[shared score]` line. |

Supply growth and the mined amount are exact (absolute values read off the
branch); the branch bonus is per-branch data, so a poll that skips a slot moves
that slot's bonus onto chain inflation.

**Fair-launch mine chain (from the mine chain output in the LRB state):**

| Metric | Type | Description |
|--------|------|-------------|
| `proxima_mine_remaining` | gauge | Remaining mintable amount R on the mine chain |
| `proxima_mine_amount_total` | counter | Cumulative amount mined: the decrease of R observed between LRB samples |
| `proxima_mine_difficulty` | gauge | Difficulty B in bits carried by the mine chain |

Unset on a ledger with no mine chain.

**Mining transaction stream (`/wsapi/v1/mining_tx_stream`, nodes that serve miners):**

| Metric | Type | Description |
|--------|------|-------------|
| `proxima_mining_stream_subscribers` | gauge | Miners subscribed to the mining stream; the cap is `api.mining_streaming.max_connections` |
| `proxima_mining_stream_refused` | counter | Subscriptions refused at capacity. A miner refused by every node it subscribes to mines on a stale view (LRB only) |
| `proxima_mining_stream_inclusions` | counter | Inclusion notices sent: a validated sequencer milestone consumed an output of a streamed transit, and miners follow that transit |

**Sequencer (only on sequencer nodes):**

| Metric | Type | Description |
|--------|------|-------------|
| `proxima_seq_milestones` | counter | Sequencer transactions submitted (incl. branches) |
| `proxima_seq_branches` | counter | Branch transactions submitted |
| `proxima_seq_targets` | counter | Sequencer target timestamps generated |
| `proxima_seq_backlog_size` | gauge | Tag-along outputs in sequencer backlog |
| `proxima_seq_own_milestones` | gauge | Own milestones in tippool |
| `proxima_seq_endorsements_N` | counter | Txs with N endorsements (N=0..8) |
| `proxima_seq_branches_early_base` | counter | Branches submitted without the slot's final milestone (built on an own milestone before tick 117) in slots where the closing milestone was left out, which a sequencer drawn for the next branch does from v1.9.10. About 1% of its branches in normal running; a rising share means finals are being missed, and such a branch almost never wins |

**Validation & storage:**

| Metric | Type | Description |
|--------|------|-------------|
| `proxima_tx_validation_time_ns` | gauge | Last transaction validation time (ns) |
| `proxima_tx_validation_num_utxo` | gauge | Inputs + outputs in last validated tx |
| `proxima_tx_validated_total` | counter | Cumulative transactions that passed Stage-3 constraint validation on this node (one increment per tx). Use `rate()` for raw-processing TPS. Includes orphans/conflicted txs that validate but never settle. |
| `proxima_tx_confirmed_total` | counter | Cumulative transactions confirmed in the LRB. Bumped from `goLoggingSync` (10s LRB poll): each time the LRB slot has advanced, `lrb.NumConfirmedTransactions` (per-branch slot delta) is added. Approximate during forking/lineage switches but those windows are rare. Use `rate()` over a few minutes for settled TPS. |
| `proxima_glb_attachmentDurationMs` | gauge | Last attachment duration (ms) |
| `proxima_glb_attachments_counter` | counter | Total attachments |
| `proxima_txStore_txCounter` | counter | Transactions stored |
| `proxima_txStore_txBytesCounter` | counter | Cumulative bytes stored |
| `proxima_txStore_hit` | counter | TxStore lookup hits |
| `proxima_txStore_txBytesSizeHistogram` | histogram | Raw transaction size distribution |
| `proxima_txStore_txBytesSeqNonBranchSizeHistogram` | histogram | Seq non-branch tx size distribution |
| `proxima_branch_mutations` | counter | Cumulative mutation commands in branch commits |
| `proxima_branch_inflation_bonus` | gauge | Branch inflation bonus of last attached branch |
| `proxima_num_tx_dependencies` | gauge | Inputs + endorsements in last transaction |
| `proxima_counter_tx_dependencies` | counter | Cumulative inputs + endorsements |
| `proxima_disk_space` | gauge | Available disk space (MB) |
| `proxima_api_totalRequests` | counter | Total REST API requests |

#### Useful PromQL queries

```promql
# Compare GC cycles between seq and access node on same machine
go_gc_cycles_total_gc_cycles_total{instance=~"<box IP>:.*"}

# Memory allocation rate (bytes/sec)
rate(go_memstats_alloc_bytes_total[1m])

# Goroutine count across all nodes
go_goroutines

# Attacher goroutines on access nodes only
proxima_general_gauge_att{instance=~".*:14001"}

# Non-seq drop rate
rate(proxima_general_gauge_nonseq_drop[1m])

# Gossip send path falling behind (gauge first, drops confirm it)
proxima_peering_outQueueMaxLen
rate(proxima_peering_outMsgDropped[1m])

# TPS (transactions received per second)
rate(proxima_peering_txReceived[1m])

# Branch commit rate
rate(proxima_seq_branches[1m])

# Raw TPS (transactions validated by this node per second; includes orphans)
rate(proxima_tx_validated_total{instance="$instance"}[1m])

# Settled TPS (transactions confirmed in the LRB per second; smooth over a few minutes)
rate(proxima_tx_confirmed_total{instance="$instance"}[5m])

# Branch mutations rate (state changes per second, scaled)
rate(proxima_branch_mutations{instance="$instance"}[1m]) * 10
```



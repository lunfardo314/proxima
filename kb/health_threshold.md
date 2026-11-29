# Branch health threshold (7/12): audit

> **LIVE — audit 2026-11-29 of `develop` at `70b81a4e`; the fixes it called for are built on `fix/health-relief` for v1.8.2 (section "Fixed on fix/health-relief").** Every place the healthy-branch fraction (7/12) is checked or relied on, and what must change to run below it. The tables describe `70b81a4e`; line numbers drift: trust the code.

Read-only audit of `develop` at `70b81a4e`. Every line number is from that commit. Scope: every place the healthy-branch fraction is checked or relied on, and what would have to change to run a network whose branches are healthy at less than 7/12, possibly permanently.

## Fixed on fix/health-relief (v1.8.2)

Not a consensus change: every library carries 7/12 and no node runs a relief window, so every verdict is the same as before. No ledger or EasyFL change.

- **Overflow-safe predicate.** `global.IsHealthyCoverageDelta` compares `coverageDelta*den` with `supply*num` in 128 bits (`math/bits.Mul64`), so no fraction overflows, relief or ledger.
- **Relief validation.** `node.readInHealthRelief` reads the slots as int64 and `global.SetHealthRelief` takes them so, rejecting anything outside [0, 2^32-1] (fatal at start) instead of wrapping. A permanent window `[0, 4294967295]` is valid. Fraction rules unchanged: `0 < numerator < denominator`.
- **The ledger fraction per slot.** `global.FractionHealthyBranch()` is replaced by `LedgerFractionHealthyBranch(slot)`, which reads `ledger.L(slot)`: a library upgrade changing the two constants applies from its slot, not to history. `FractionHealthyBranchAt(slot)` falls back to it. The sequencer's relief warning uses the branch's slot, the backlog's start-tips error the current slot (and the relief-aware fraction).
- **The relief on the API.** `/api/v1/node_info` carries an optional `health_relief` object (`from_slot`, `to_slot`, `numerator`, `denominator`), absent without relief; `proxi node info` prints it. `NodeInfo.FractionHealthyBranchAt(slot, ledgerFraction)` is the wallet-side twin of the node's function, and `proxi node lrb` / `proxi node info` judge the LRB's health by it at the branch's slot. The ledger fraction proxi passes is still that of `/ledger_constants` (the newest library), the same for every slot today.
- **The "UNDER HEALTH RELIEF" warning** is logged at most once in 60 slots (`reliefWarningPeriodSlots`, about ten minutes), so a long window stays visible without a line per branch.
- **Comments.** The stale comments of the last section are fixed (comments only), and the typo "franction".
- **Tests.** `global/health_relief_test.go`: slot range rejection, the permanent window, the predicate with products beyond 64 bits, the node-info window and its JSON shape.

Out of scope, unchanged: `proxi db ...` commands never install relief and so judge a local DB by the ledger fraction (see (b) 4); the fraction itself; any ledger or EasyFL change. Still no core, sync or sequencer test runs at a non-trivial fraction (see "Tests that pin the fraction").

## The definition, in one place

- Predicate: `global.IsHealthyCoverageDelta(coverageDelta, supply, f)` = `coverageDelta*den > supply*num` (global/types.go:189-191). Strictly greater. Integer cross-multiplication in uint64.
- Ledger fraction: `global.FractionHealthyBranch()` (global/global.go:876-882) reads `ledger.L(base.MaxSlot).HealthyCoverageNumerator/Denominator`, i.e. the newest library the node holds, not the library of the branch's slot.
- Relief-aware fraction: `global.FractionHealthyBranchAt(slot)` (global/global.go:925-930) returns the relief fraction when `from_slot <= slot <= to_slot`, else the ledger fraction. `global.IsHealthyBranchAt(slot, cd, supply)` (global.go:934-936) applies it. `BranchData.IsHealthy()` (ledger/multistate/roots.go:654-656) calls `IsHealthyBranchAt` with the branch's own stem slot. So everything built on `IsHealthy()` is relief-aware.
- Relief config: `node.readInHealthRelief` (node/node.go:184-206), section `health_relief` (from_slot, to_slot, numerator, denominator), installed by `global.SetHealthRelief` (global/global.go:902-911). The template documents it at proxi/config_cmd/node_config.template:242-257.

## Table of sites

Fraction source: **R** = relief-aware (`FractionHealthyBranchAt` / `IsHealthyBranchAt` / `BranchData.IsHealthy`); **L** = ledger constant directly (`FractionHealthyBranch()` or `consts.HealthyCoverage*`); **lit** = literal.

### Ledger and library

| Site | Role | Source | Relief-aware? | Effect when unhealthy |
|---|---|---|---|---|
| ledger/def/def_constants0.json:236-252 | `constHealthyCoverageNumerator`, `constHealthyCoverageDenominator` (templated) and EasyFL `healthyCoverageDelta(supply, cd)` | template values | n/a | None on validity: no EasyFL rule calls `healthyCoverageDelta` (only its definition and a comment in lock_stem.easyfl reference it) |
| ledger/def_constants0.go:220-228 | `DefaultHealthyCoverageNumerator = 7`, `Denominator = 12`; 0/0 in `InitParameters` means 7/12 | **lit 7/12** | n/a | Genesis-time value of the two constants |
| ledger/lib.go:180-181 | Test ledger params: 0/1 (every positive delta healthy) | lit | n/a | Tests only |
| ledger/lib_singleton.go:499-504 | `WithHealthyCoverageFraction` option; no caller in the repo | param | n/a | — |
| ledger/constants.go:165-170 | Reads both constants into `Library` constants; asserts denominator > 0 | library | n/a | Panics at load if den = 0 |
| ledger/inflation_fun.go:86-105 | `Library.IsHealthyCoverageDelta` via the EasyFL function | library | No | Called only by ledger/tests/claude_healthy_coverage_test.go; no production caller |
| ledger/def/lock_stem.easyfl:113-120 | Comment: health intentionally NOT enforced in the stem lock | — | — | Confirms: an unhealthy branch is a valid transaction |
| ledger/def/lock_mine.easyfl:77-81 | Comment: emission flat phase sized to end when genesis capital can no longer commit a healthy branch alone | design intent | — | No rule; see (c) below |
| ledger/def_constants0.go:91-98 | `DefaultMineAmountBase` sized by the same 7/12 argument | design intent | — | No rule |
| ledger/txbuildercore/constants.go:128-129, 191-192, 244-245, 314-315 | Wallet-side copy of the two constants, served by `/api/v1/ledger_constants` | L | No | Display only |

### Node core

| Site | Role | Source | Relief-aware? | Effect when unhealthy |
|---|---|---|---|---|
| core/attacher/wrapup.go:237-241 | Branch acceptance on real-time attachment (baseline slot < branch slot), bootstrap sequencer exempt | R | Yes | Branch rejected: attacher error, vertex BAD. Sync re-attachment (foreign baseline) exempt |
| core/attacher/wrapup.go:291 | `EvidenceBranchSlot(slot, healthy)` feeds the memDAG's latest healthy slot | R | Yes | Latest healthy slot not advanced |
| core/core_modules/branches/branches.go:787 | In-memory LRB selection (`Branches.FindLatestReliableBranch`, 773-830): only healthy branches are candidates (D8 heaviest, tips within half its absolute coverage) | R | Yes | No healthy branch in memory: falls back to the DB scan (797) |
| ledger/multistate/roots.go:536 | DB LRB selection `FindLatestReliableBranch` (519-597) | R | Yes | No healthy branch at all: returns nil (no LRB) |
| ledger/multistate/roots.go:438-446 | `FindLatestHealthySlot` | R | Yes | Returns (0, false) |
| ledger/multistate/roots.go:451-464 | `FirstHealthySlotIsNotBefore` | R | Yes | false |
| ledger/multistate/roots.go:675 | `branchAggregateLines` display | R | Yes | Display |
| core/workflow/access.go:77-80 | `IsSynced()`: a healthy branch in slot now-1 or now | R | Yes | Node not synced: the sequencer does not start (sequencer/v3/sequencer.go:435), snapshots are skipped (core/core_modules/snapshot/snapshot.go:160), snapshot cleanup postponed (core/core_modules/snapshot_restore/snapshot_restore.go:233) |
| core/memdag/memdag.go:633-645 | Cache of latest branch / latest healthy branch slot | caller's bool (R) | Yes | — |
| core/memdag/memdag.go:326, 381, 573-580 | Pruning criterion "confirmed deep": vertex in a branch set `branchPruneDepth` (3) slots behind the latest healthy slot | R | Yes | Confirmed vertices are not pruned; TTL and size backstop still apply |
| core/memdag/memdag.go:519-555 | `cleanupBranchVerticesNoLock`: deep branches and rootless forks dropped relative to the latest healthy slot; whole map cleared if that slot is 24 slots stale | R | Yes | Branch tracking map cleared after 24 slots without a healthy branch |
| core/memdag/memdag.go:652-676 | `LatestBranchSlots`: synced = latest branch within 2 slots and latest healthy within 6; on cold cache reads `FindLatestHealthySlot` and **asserts one exists** (665) | R | Yes | **Panic** (`assume healthy slot exists: FIX IT`) if the DB holds no branch healthy under the current rule |
| core/core_modules/forward_sync/sync.go:575-611 | `retargetDepthCap`: depth-cap retarget relative to latest healthy slot | R | Yes | No healthy slot: no retarget |
| core/core_modules/forward_sync/sync.go:658-713 | `syncTick`: latest healthy slot is the committed floor, the gap, the refuse check (`maxSyncSlotsBehind`, 709) and the common-start probe | R | Yes | No healthy slot: warning, sync tick does nothing (660-662); an old healthy slot makes the node refuse sync |
| core/core_modules/forward_sync/sync.go:288 | Canonical-lineage check compares local LRB with sources' LRB | R (via LRB) | Yes | No LRB: fail-open |

### Sequencer

| Site | Role | Source | Relief-aware? | Effect when unhealthy |
|---|---|---|---|---|
| sequencer/v3/task/proposer.go:103-111 | Proposer gate: no branch proposal below the threshold of the target slot (bootstrap exempt) | R | Yes | Branch proposal discarded |
| sequencer/v3/sequencer.go:884-903 | Submit gate for a branch | R | Yes | `WON'T SUBMIT BRANCH ... insufficient coverage delta` |
| sequencer/v3/sequencer.go:887-893 | Warns `SUBMIT BRANCH ... UNDER HEALTH RELIEF` when the branch passes only because of relief | **L** (comparison only) | Bypass, logging only | Under a permanent relief this warns on every branch |
| sequencer/v3/sequencer.go:1111-1113, 1146 | No-branch mode stop-consolidation target (`stopConsolidationFraction` = `FractionHealthyBranchAt(currentSlot)`), against LRB supply | R | Yes | Keeps seeking coverage (strategy_async.go:438) |
| sequencer/v3/sequencer.go:435 | Start gate `OnCanonicalLineage() && (IsSynced() || mustBootstrap)` | R (via IsSynced) | Yes | Sequencer waits |
| sequencer/backlog/backlog.go:511-514 | Start tips loaded from the LRB | R (via LRB) | Yes; error text prints the **L** fraction (and has a typo "franction") | Sequencer start fails |
| sequencer/v3/task/proposer_bootstrap.go:49-55, core/core_modules/txinput_queue/txinput_queue.go:750-753 | Bootstrap condition `NetworkStuckAt(lrbSlot, slot)`: no LRB for `BootstrapLRBLagSlots` = 3 slots (global/global.go:852, 868-870) | R (via LRB) | Yes | Bootstrap proposers fire; unsolicited bootstrap txs accepted |
| sequencer/v3/task/proposer.go:118-123 | No proposal on a baseline older than the LRB | R (via LRB) | Yes | — |
| Other LRB consumers (delegationpool.go:208/285/543, backlog.go:239/448, sequencer.go:496/996/1013, own_milestones.go:148, workflow/access.go:238) | State reads from the LRB | R (via LRB) | Yes | Stale or nil LRB state |

### API and wallet

| Site | Role | Source | Relief-aware? | Effect when unhealthy |
|---|---|---|---|---|
| api/monitor/monitor.go:533, 550-553 | Monitor: fraction, `healthy`, `healthy_coverage_needed` at the LRB slot | R | Yes | Display; the page computes the percentage from these fields (api/monitor/monitor.html:315, 363) |
| api/monitor/monitor.go:809 | `SequencersToStop` | R | Yes | Display |
| node/apiserver.go:90-112, api/api.go:292 | Sync info: `synced`, `latest_healthy_slot` from `LatestBranchSlots` | R | Yes | API reports not synced |
| ledger/multistate/json.go:74-91 | `BranchDataJSONAble.Lines`: healthy line under a fraction passed in | caller | Caller decides | — |
| proxi/node_cmd/lrb.go:38, 40; proxi/node_cmd/node_info.go:34 | `proxi node lrb` / `node info` print healthy under the node's `/ledger_constants` | **L** | **No** | Shows `healthy(7/12): false` for branches the node accepts under relief |
| proxi/db_cmd/{lrb,findtx,ulist,chains,counttx,branches,chainstats}.go | `multistate.FindLatestReliableBranch` on a local DB; proxi never calls `SetHealthRelief` | R in code, but no relief installed in the proxi process, so effectively **L** | **No** | Under relief these commands find an older LRB than the node, or none |

Not health-related despite matching the grep: every hit in `peering/` and proxi/node_cmd/mine/mine_stream.go:149 ("healthy peer/connection"), core/core_modules/snapshot_restore/restore.go:136, core/memdag/memdag.go:123-129. core/core_modules/snapshot_restore/too_old_recovery.go decides on the latest committed slot, not health.

## What must change to permit lower health

### (a) Already covered by `health_relief`

Every consensus-relevant decision goes through `IsHealthyBranchAt` / `BranchData.IsHealthy` and so already honours the window: attacher acceptance, in-memory and DB LRB selection, `FindLatestHealthySlot` / `FirstHealthySlotIsNotBefore`, `IsSynced` and everything gated on it (sequencer start, snapshots, cleanup), memDAG pruning and the synced flag, forward sync, both sequencer branch gates, the no-branch stop target, the bootstrap condition (via the LRB), the monitor and the sync API.

A permanent lowering is possible today with node config alone: `from_slot: 0` (or the first slot to relax), `to_slot: 4294967295`, any `0 < numerator < denominator`. Validation in `SetHealthRelief` (global/global.go:903-908) is only: `from_slot <= to_slot`, `denominator > 0`, `0 < numerator < denominator`. There is **no** minimum fraction, **no** `>= 1/2` floor (stated on purpose in kb/archive/shipped/bootstrap_transactions.md §4 and core/resilience.md:268), **no** maximum window length. Two unchecked edges: `viper.GetInt` is cast to `uint32` (node/node.go:192-193), so a slot above 2^32-1 wraps; and numerator and denominator are not bounded in size, so `supply*num` overflows uint64 once `num` exceeds about 18,000 at the supply ceiling (1e15 motes, `DefaultTargetBaseSupply = base.GPROX`). With small fractions (e.g. 1/2, 5/12) neither matters.

Operational conditions of a permanent relief, from the code:

- Every node, including any node that joins later or re-syncs, must carry the same section. Health is judged per branch slot at read time, so a node without it judges the same committed branches by 7/12: different LRB, and forward_sync.go:288-337 may declare a fork and hold its sequencer off.
- The section must never be removed or shortened over slots already committed under it. Branches healthy only under relief become unhealthy retroactively: the LRB and the latest healthy slot drop back to the last branch healthy at 7/12, `IsSynced` goes false, sync refuses (sync.go:709), and with none at all `LatestBranchSlots` panics (memdag.go:665).

### (b) Node code that bypasses relief

None of these changes consensus; all are display or out-of-node tools:

1. sequencer/v3/sequencer.go:887 compares with `FractionHealthyBranch()` to log "UNDER HEALTH RELIEF". Under a permanent relief it logs on every branch. Fine for a window, noisy for a permanent setting.
2. sequencer/backlog/backlog.go:513 error message prints the ledger fraction.
3. `proxi node lrb` and `proxi node info` (proxi/node_cmd/lrb.go:38, 40; node_info.go:34) use the ledger constants from `/ledger_constants`. Nothing on the API exposes the relief window, so the wallet cannot know it.
4. `proxi db ...` commands that compute the LRB from a local DB (list in the table) never install relief.

For a persistent lower fraction, the cleaner option is to make the ledger constant itself lower (c), which fixes all four at once; or to serve the effective fraction (relief included) on the API and read it in proxi.

### (c) Ledger / hardfork items

- **No validity rule depends on the fraction.** No EasyFL rule calls `healthyCoverageDelta`; lock_stem.easyfl:113-120 says so explicitly, and grep finds no other use in any `.easyfl` or the library JSON. Inflation, the branch bonus, the mine lock and the stem do not read it. Lowering health is node policy, not a validity change.
- **The constants are, however, part of the library.** `constHealthyCoverageNumerator/Denominator` are library symbols (def_constants0.json:236-247), so changing the value the ledger carries means either a new genesis (`InitParameters.HealthyCoverage*` or `WithHealthyCoverageFraction`) or a library upgrade replacing the two bodies (same arity, no new symbol). That is a library change every node must take, even though no transaction's validity changes.
- **Caveat if done by library upgrade:** `FractionHealthyBranch()` reads `ledger.L(base.MaxSlot)`, the newest library the node holds, not the library active at the branch's slot. A lowered constant would apply to every slot, history included, as soon as a node runs the release, not from the activation slot. To make it slot-exact, `FractionHealthyBranchAt` would have to read `ledger.L(slot)`.
- **Design assumptions sized on 7/12, not enforced:**
  - Mine emission: the flat phase (`DefaultMineAmountBase`, def_constants0.go:91-98; lock_mine.easyfl:77-81) is sized so mined supply reaches M = 5I/7, where the genesis share drops to 7/12. At fraction f the genesis capital commits alone until I/(I+M) = f, i.e. M = I(1-f)/f (I at 1/2, 7I/5 at 5/12). The flat phase would end while one party still controls the network. ledger/tests/mine_schedule_test.go:93-99 pins `5*I/7`.
  - Shared score (kb/dag_semantics.md, the shared-part paragraph): the guarantee "holdings below 7/24 of the supply suffice" uses "a healthy P consolidated at least 7/12". At fraction f the bound becomes f/2. The shared-part code itself (core/vertex/past_cone.go:1490, 1566) uses a fixed "twice the support above D" and does not read the fraction.
  - core/resilience.md:211, 268, 344-372, 667 and kb/research/split_slots.md:140-172 reason with 7/12 and 5/12 (θ = 1/12).

### (d) Risks below 1/2

- **Two conflicting branches can both be healthy without any double counting.** At f < 1/2, two disjoint camps each holding more than f produce healthy branches in the same slot. Both are accepted (wrapup.go:237-241 checks health only against the branch's own aggregates), both are LRB candidates.
- **LRB ambiguity becomes persistent.** `FindLatestReliableBranch` (roots.go:554-597; branches.go:806-830) keeps every healthy tip of the heaviest one's slot with at least half its absolute coverage and walks back to the newest branch known in all of them. Two sides of similar weight keep the LRB at the fork point for as long as both keep branching. After 3 slots (`BootstrapLRBLagSlots`, global.go:852) `NetworkStuckAt` is true: bootstrap proposers fire and unsolicited bootstrap transactions are accepted (proposer_bootstrap.go:49-55, txinput_queue.go:750-753). Snapshots then use a stale LRB (snapshot.go:164), and LRB-based sequencer state (delegation pool, backlog) goes stale.
- **Finality weakens to "the heavier side wins later".** A node that sees only one side takes it as its LRB. When the sides meet, D8's `HeavierBranch` (ledger/multistate/absolute_coverage.go:62-73) picks one, and the other side's "reliable" branches are rolled back. Above 1/2 this needs double-counted stake (kb/research/split_slots.md:140-147); below 1/2 a plain partition does it. A minority can also advance consensus on its own while the rest is offline or partitioned, which is the case health was meant to exclude (global.go:890-891, core/resilience.md:268).
- At f >= 1/2 the double-count case of split_slots.md stays as it is. Lowering toward 1/2 shrinks the 7/12 - 1/2 margin (θ = 1/12) that the split-slot analysis uses as its bound.

## Tests that pin the fraction

- ledger/tests/mine_schedule_test.go:93-99: emission flat phase ends at M = 5I/7 (the 7/12 argument, literal). Breaks if the schedule is resized for another fraction.
- global/health_relief_test.go:13-49: window bounds and validation (rejects from > to, den = 0, num >= den; accepts 4/12). Does not pin 7/12, and the test ledger runs at 0/1.
- node/health_relief_start_test.go:15-30: the section is read before the ledger is initialised (1/3).
- ledger/tests/claude_healthy_coverage_test.go:21-58: EasyFL `healthyCoverageDelta` agrees with the Go cross-multiplication for whatever fraction the library carries. Does not pin 7/12.
- ledger/txbuildercore/constants_test.go:50-51: JSON round trip with 1/2.
- tests/sequencer_test.go:417-418: a comment says the boot sequencer must clear 7/12, but tests run on `InitWithTestingLedgerData` (tests/init.go:61), whose fraction is 0/1 (ledger/lib.go:180-181). The comment is stale.

No core, attacher, memDAG, sync or sequencer test runs at 7/12: the test ledger uses 0/1, and `WithHealthyCoverageFraction` has no caller. So no test exercises a non-trivial fraction against attachment, LRB or sync, and none would catch a regression there.

## Stale or wrong comments (fixed on fix/health-relief, comments only)

- global/types.go:186-188: says the stem lock evaluates `healthyCoverageDelta`. It does not (lock_stem.easyfl:113-120).
- ledger/inflation_fun.go:83, 85: "`> 2 * supply * numerator`" (there is no factor 2) and "on-chain (stemLock) checks".
- ledger/multistate/roots.go:436: "`> numerator/denominator * 2 * totalSupply`" (no factor 2).
- ledger/def_constants0.go:31-32, ledger/lib.go:175, ledger/lib_singleton.go:493: call it the "on-chain healthiness check".
- sequencer/backlog/backlog.go:513: "franction", and it prints the ledger fraction, not the relief one.
- tests/sequencer_test.go:417-418: the 7/12 remark (see above).

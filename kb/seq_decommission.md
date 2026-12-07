# Sequencer decommissioning

> Phase A BUILT 2026-11-06, released in v1.5.2p1; phase B a draft (spec written and revised the same
> day); **phase C, the decommissioning hints, specified and built 2026-12-07 on `feat/seq-decommission-hints`,
> for v1.9.1** (section "Phase C" below: node and wallet policy, no ledger change). Phases A and B: **Phase A**, this document: an upper bound on the sequencer's frozen coverage, set in its
> sequencer data. It is node and wallet policy, needs no ledger change, and is to be implemented and
> shipped now. **Phase B**, `proxi node seq unfreeze`: the controller stops its own sequencer's
> freezes early and takes back the unearned advance. It needs a change to the delegate lock, so it
> waits as a draft in `.internal/ledger_upgrade_backlog.md` (gitignored) until a library upgrade takes it. Phase A touches
> `sequencer/seqdata`, `sequencer/txbuilder_seq`, the proposers of every sequencer version,
> `ledger/txbuildercore/seq_rating.go`, `api`, `consolidator`, `proxi/node_cmd/seq_cmd` and
> `proxi/node_cmd/delegate`.

## The problem

A sequencer that freezes delegations prepays each delegator the delegator's share of the
inflation for the whole frozen span (the *advance*), up to 60 epochs of 600 slots, about 4.3 days.
It earns the advance back slot by slot through the inflation on its frozen coverage. Stopping such
a sequencer is bad for both sides:

- **The sequencer** loses the part of every advance the remaining span will not earn back. A
  stopped chain earns no inflation.
- **The network** loses the sequencer's coverage at once, its own balance and every frozen
  delegation with it. The delegators' tokens stay locked until their freezes run out, contributing
  nothing, since nobody freezes them again.

Stopping costs nothing when nothing is frozen: the controller stops the node and ends the chain
with `proxi node endchain`. Decommissioning is therefore the work of getting from "many frozen
delegations" to "none" without either loss.

There are two speeds:

- **Slow (phase A).** The controller sets the bound to 0. The sequencer freezes nothing more, every
  freeze runs out within at most 60 epochs, and the sequencer loses nothing. Its coverage fades out
  epoch by epoch as the freezes expire, not all at once.
- **Fast (phase B).** The controller has the sequencer put its frozen delegations on hold now, and
  the sequencer takes back the unearned part of each advance within a bound the delegate lock
  enforces. The coverage drops at once. This is for when four days is too long.

A bound is more general than an on/off switch. Between 0 and unlimited, it lets an operator cap how
much delegated capital the sequencer takes on: what it can afford to advance, or what it wants to
hold before winding down gradually.

## The bound: `max_frozen`

### The key

A new key in the sequencer data on the sequencer's chain output (`sequencer/seqdata`):

```go
// MaxFrozen is the most frozen coverage, in motes, the sequencer takes on: it
// freezes a delegation only while its frozen coverage stays at or under it.
// nil (key absent) means unlimited; 0 means it freezes nothing, so once the
// freezes it holds run out it can be stopped at no loss.
MaxFrozen *uint64 `json:"max_frozen,omitempty"`
```

A pointer, because absent and 0 mean opposite things: `omitempty` leaves out a nil pointer, never a
pointer to 0. The bytes stay deterministic, as `MarshalJSON` requires. Added to `knownKeys`.
`Clone` copies the value, not the pointer.

Set with `proxi node seq set-params --max_frozen <motes>` and removed with
`proxi node seq set-params --max_frozen unlimited` (a string flag), through the same `set sequencer data`
request (code 2) as every other key. It is therefore authorised by the controller and takes effect
from the milestone that consumes the request. `--json` carries it like any key. `seq info`, the chain
explorer, the API sequencer list (`server.go`, beside `EnforceFreezeBounds`) and the monitor show
it, with the current frozen coverage beside it.

It is unrelated to the existing `freeze_bounds` key, which enforces the ledger's coverage
contribution upper bound (`CoverageContributionUpperBound`) on balance plus frozen coverage. When
both are set, both apply.

### What it bounds

The sequencer's frozen coverage is cell 0 of the frozen-coverage vector on its chain output
(`FrozenCoverage(0)`, `AmountIndexFrozenCoverage`): the delegated amount frozen in the current
epoch. It rises when the sequencer freezes or tops up a delegation, and falls when a freeze runs
out or is stopped.

### The sequencer

Read off the sequencer's own predecessor output (`origSeqData`), like every other key.

- **Freezes.** `SeqTxBuilder.FreezeDelegation` already computes `projectedFrozen0`, the cell 0
  after the freeze, for the `freeze_bounds` check. With the bound set, a freeze that would take
  `projectedFrozen0` above it is skipped with `valid = true`. The delegation is not blacklisted, and
  is frozen once there is room again. The freeze pass goes on to the next candidate, since a smaller
  delegation may still fit. With the bound at 0 the proposers' `insertDelegations`
  (`sequencer/v2`, `v3`) return before reading the pool, so no candidate is fetched. The
  bound holds in bootstrap mode too, which otherwise spends the whole budget on refreezing.
- **Top-ups.** A top-up request (code 4) is a freeze: it freezes the delegation, or adds to its
  frozen amount. The same check applies to it, through the same cell. A top-up that does not fit
  waits in the backlog for room, as any request the current milestone cannot take, and its sender
  can reclaim it from `constTagAlongSlots` (30 slots) on.
- **Tag-alongs.** Nothing else changes. Plain tag-alongs, fees, mine transits, set-params,
  withdraw and askstop requests are handled as before, and the sequencer stays an ordinary
  tag-along target. The delegation pool keeps tracking every delegation, frozen or not.

Raising or removing the bound resumes freezing at the next milestone. Delegations whose freezes ran
out in the meantime are frozen again normally, unless their masters moved them.

### The wallet

A sequencer with no room is never a delegation target. The tag-along draw is not affected.

- **Rating.** `SequencerCandidate` gets `MaxFrozen *uint64`, filled by `api.SequencerCandidate`
  from the seq data. Its room is `MaxFrozen - FrozenCoverage`, or unlimited when nil, and 0 when the
  frozen coverage is above the bound, as it is right after the bound is lowered. `DelegationCandidates`
  drops a candidate with no room, as it drops one leaving delegators nothing. That one filter reaches
  `proxi node delegate` (random target), the consolidator, the miner's reward placement and the
  API ratings, and so `proxi node seq_rating` and the monitor.
- **Amount.** A wallet placing a known amount (`delegate`, `delegate topup`, the consolidator, the
  miner's new-delegation and top-up options) also drops a candidate whose room is below that amount.
  The room is read off the LRB state and moves as freezes run out, so it is an estimate; the
  sequencer's check is the one that holds.
- **Pinned target.** `proxi node delegate <amount> -t <seq>` and `delegate topup` to a sequencer
  without room for the amount refuse, with a message giving the bound and the frozen coverage.
  `SelectDelegationTarget` with such a pinned target returns an error: a consolidator pinned to it
  defers, as it does for a pinned target that is inactive, and a miner falls back to the draw.
- **Consolidator.** A spendable delegation (unfrozen or on hold) whose target has no room for it is
  re-delegated at the next tick, without waiting the one epoch the consolidator otherwise allows an
  unfrozen delegation. That brings the delegator's tokens back into coverage at another sequencer.

The ledger still lets anyone create a delegation to any sequencer. One to a sequencer without room
stays unfrozen, and its master can take it back at any time.

## The count cap: `max_frozen_delegations`

Added the same day. The sequencer always had a per-epoch cap on how many delegations it freezes,
default 300, but it was the node config key `sequencer.max_frozen_delegations`, which no wallet
can see: a sequencer at its cap kept being drawn as a target and left the delegation unfrozen. The
cap is now a key of the sequencer data, the node config key is ignored (the node logs a warning
when it is set) and is marked deprecated on the docs site.

```go
// nil (key absent) means DefaultMaxFrozenDelegations (300); 0 means it freezes nothing.
MaxFrozenDelegations *uint32 `json:"max_frozen_delegations,omitempty"`
```

Set with `proxi node seq set-params --max_frozen_delegations <n>`, back to the default with
`--max_frozen_delegations default`. Shown by `seq info`, the chain explorer, the monitor and the
target info API.

**What it bounds.** A freeze goes into the latest lightly loaded epoch, among those it can run to,
that holds fewer than the cap of the sequencer's frozen delegations; when every reachable epoch is at
the cap, the delegation waits (`latestArgminUnderCap` in the proposers). The counts come from the
sequencer's in-memory delegation pool, no state scan. Its purpose is the re-freeze burst: all
delegations frozen into one epoch unfreeze at the same slot and become freezable together, and one
milestone holds about 275 freezes. It bounds work per milestone, where `max_frozen` bounds capital;
neither replaces the other. Bootstrap mode lifts it, as before, unless it is 0.

**0.** Like `max_frozen 0`, the sequencer freezes nothing: `FreezesNothing` is true when either cap
is 0, the freeze pass does not run, and every top-up request waits, one of a delegation already
frozen included.

**Front ends.** A cap of 0 drops the sequencer from the delegation draw, like a `max_frozen` with no
room. A positive cap needs the sequencer's frozen delegations per epoch, which its output does not
carry, so it is checked for the chosen target only (`consolidator.DrawDelegationTarget`, shared by
the consolidator, the miner and `proxi node delegate`): a drawn target found full is dropped and the
draw repeated, a pinned one is refused. The check (`FreezeCountRoom`) reads the delegations addressed
to the target with one query, and only when the cap times the frozen epochs fits in the query's limit
of 2,000 outputs: above that a sequencer cannot be seen full and is taken as having room. At the
default cap (300 x 60) no query is made. It counts settled freezes only, so it errs towards "has room";
the sequencer's own check is the one that holds, and a delegation it leaves unfrozen is moved by the
consolidator after 60 slots.

## Decommissioning with phase A

1. `proxi node seq set-params --max_frozen 0`.
2. Wait until nothing is frozen, at most 60 epochs, about 4.3 days. Delegators who want out
   earlier can still askstop.
3. Wait until no tag-along requests addressed to the sequencer are left unconsumed, and withdraw the
   balance (`proxi node seq withdraw`) while the node still runs, since withdrawal is a request.
4. Stop the node, then end the chain with `proxi node endchain`. Ending the chain while the node runs
   makes the two compete for the chain output.

## What else decommissioning needs

The first three belong to phase A; the rest are notes.

1. **Decommissioning status in `proxi node seq info`.** One block: the bound and the frozen
   coverage; the frozen delegations (count, amount); the slot by which the last freeze runs out, as a
   date; the unearned advance that would be lost by stopping now; and the tag-along requests addressed
   to the sequencer still unconsumed in the LRB state (they are indexed under its chain ID). The
   last line answers "can I stop now": nothing frozen and no pending requests.
2. **The runbook above, on the docs site's `run_sequencer` page.**
3. **Keep the capital in coverage.** The sequencer's own balance is usually its biggest
   contribution to coverage. Withdrawn to the controller as a plain output, it contributes nothing.
   The runbook should say to delegate it to other sequencers (`proxi node delegate`, or the
   consolidator in `autodelegate` mode), where it counts again once frozen. That is the main lever
   for "minimum impact on coverage", more than anything done with the delegations.
4. **Delegators left unfrozen.** Their tokens are safe; the master path does not need the target to
   exist. Masters running the consolidator are re-delegated automatically. Others earn nothing until
   they act. `proxi node delegate status` should flag a delegation whose target has no room, is
   inactive or is gone, and say what to do.
5. **Bootstrap mode.** A sequencer with the bound at 0 does not refreeze in bootstrap mode either. A
   founder with a large share of coverage should not set it while the network is recovering from an
   outage.
6. **Succession instead of decommissioning.** When the operator only wants to stop running the node,
   not to take the capital out, handing the chain to a new holder (`control_succession.md`) keeps
   every freeze and every delegation in place, with no impact on coverage. That spec is not built;
   decommissioning is the fallback until it is.
7. **Phase B**, the fast path: `.internal/ledger_upgrade_backlog.md` (gitignored), section "Controller-side unfreeze".

## Phase C: decommissioning hints

Phase A empties a sequencer of frozen coverage, but says nothing about where the delegations go. Each freeze that runs out leaves a delegation its master must move, and today a moved delegation goes to a `random` target. Phase C lets the controller say, in the sequencer data, that the sequencer is going away and which sequencer should take its delegations. Both keys are hints read by wallets; the sequencer's own behaviour does not change, and stopping freezes stays `max_frozen: 0`. Node and wallet policy only: no ledger change, no EasyFL symbol, no interaction with library upgrade 9.

Decided by the user, 2026-12-07: the alternative must pass a `random` target's rules, without the draw; `decommissioning` is only a hint; down is inactive for more than one epoch, and today's rule that moves a delegation off an inactive target stays; one hop; a decommissioning sequencer leaves the delegation draw.

### The keys

```go
// Decommissioning tells readers the sequencer plans to stop. A hint for wallets
// placing delegations; the sequencer itself behaves as before.
Decommissioning bool `json:"decommissioning,omitempty"`
// AltTarget is the sequencer the controller suggests for delegations to this one
// while it is decommissioning or down. nil when none.
AltTarget *base.ChainID `json:"alt_target,omitempty"`
```

Both added to `knownKeys`, `Clone` copies the chain ID. A build that predates them keeps them through `extra`, as any unknown key. The chain ID adds about 80 bytes to the sequencer data, paid for in the chain output's storage deposit.

Set with `proxi node seq set-params --decommissioning true|false` and `--alt_target <chain ID>|none`, through the same set sequencer data request (code 2) as every other key; `--json` carries them like any key. `set-params` refuses to set an `alt_target` that is the sequencer's own chain ID or is not known to the LRB state as a sequencer chain, through `--alt_target` and `--json` alike: nothing is submitted. `seq info` and the chain explorer's sequencer view show both.

Trust: only the controller can set the sequencer data, so the hints are the controller's word. A wallet checks nothing about them beyond what it checks of any target: the alternative must be an eligible delegation target at the time it is used.

### Down

A sequencer is **down** when it has been inactive (`kb/sequencer_rating.md`: no output in the LRB state within 5 slots of the LRB, or one produced by a bootstrap transaction) for more than one delegation epoch, 600 slots, about 1 h 42 min: its output in the LRB state is more than 600 slots older than the LRB. Read off the output already fetched, no history.

### The rating

A decommissioning sequencer is no delegation target: `DelegationCandidates` drops it, as it drops one with no room under `max_frozen`. That one filter reaches the `random` target of `proxi node delegate`, the consolidator, the miner's reward placement and the API ratings (`proxi node seq_rating`, the explorer, the monitor). The tag-along draw is unchanged: the sequencer keeps running and consuming tag-alongs until it stops.

A pinned target that is decommissioning is still used, since the holder chose it: `proxi node delegate -t` and `delegate topup` print a warning, the consolidator and the miner log one. A decommissioning sequencer with room keeps freezing, so a pinned delegation still earns.

### The consolidator

The tidy step's stale rule gains one case: a consumable delegation whose target is decommissioning is stale, and is re-delegated at the next tick. Since a frozen delegation is not consumable, this takes each delegation as its freeze runs out, inside the safe revocation window where only the master can act, before the target can freeze it again.

Wherever the consolidator moves a consumable delegation away from its target (re-delegation, fold into it, top-up by the master path), the new target is chosen in this order:

1. the configured `autodelegate` sequencer, when there is one, as today;
2. otherwise, when the current target is **decommissioning or down** and names an `alt_target`, that sequencer, if it is eligible;
3. otherwise a `random` target, as today.

**Eligible** means what a `random` target must pass, without the draw: active, not decommissioning (so not down either), leaves delegators something, can freeze (minimum sequencer balance or coverage), room for the amount under `max_frozen`, room under `max_frozen_delegations` (`FreezeCountRoom`), a tag-along fee within the ceiling. The lottery range of upgrade 9 (`WithinLotteryRange`) is a preference among drawn candidates, not a gate, and is not applied to the alternative.

**One hop.** Only the current target's `alt_target` is followed. An alternative that is itself decommissioning or down is not eligible, and its own `alt_target` is not read: the delegation goes to `random`. An `alt_target` not known to the LRB state as a sequencer chain (the chain never existed, has ended, or is not a sequencer), or naming the sequencer itself, is a no-op: the wallet logs a warning and delegates nothing to it, and the delegation goes to `random`. `set-params` refuses such a value when it is set, but a chain known then can end later.

**Short outages.** A target inactive for less than an epoch is treated as today: a consumable delegation on it is stale and moved to a `random` target at the next tick, without reading its `alt_target`. The epoch only decides when `alt_target` is followed, so a brief outage does not send delegations to the alternative. Frozen delegations on a down target become consumable when their freezes run out, long after the epoch, and so follow the alternative.

### `proxi node delegate`

`delegate chain <chain ID>` without `-q` re-delegates an existing delegation to a `random` target; it follows the same order as the consolidator, the current target's `alt_target` first when that target is decommissioning or down and the alternative eligible. `delegate status` marks a delegation whose target is decommissioning or down.

### Decommissioning with phase C

1. `proxi node seq set-params --decommissioning true --alt_target <chain ID> --max_frozen 0`, in one request.
2. Wallets stop drawing the sequencer; each freeze that runs out is moved by its master's consolidator to the alternative, or to `random`.
3. Then as phase A: wait until nothing is frozen and no request is pending, withdraw, stop, end the chain.

Without `--max_frozen 0` the sequencer keeps freezing delegations that are pinned to it or whose masters run no consolidator; with it, phase A's bound stops that. The two are kept separate on purpose: an operator may announce the move well before it stops freezing.

## Tests

- `sequencer/seqdata`: absent, 0 and a value round-trip to the same bytes; absent reads as
  unlimited and 0 as 0; `Clone` does not share the pointer.
- `txbuilder_seq`: with a bound, a freeze that would exceed it is skipped and leaves the builder
  unchanged, while a smaller one that fits is taken; a top-up is held back the same way. At 0 nothing
  is frozen, and tag-along requests other than top-ups are taken as before.
- `txbuildercore`: `DelegationCandidates` drops a candidate with no room. A placement with an amount
  drops one with too little room. A pinned target without room errors.
- `tests/`: a multi-sequencer run in which one sequencer is set to 0 and its delegations run out and
  are not refrozen, while it keeps consuming tag-alongs; then the bound is removed and it freezes
  again. Core tests under `-race`.
- Phase C, `sequencer/seqdata`: both keys round-trip, absent ones leave the bytes unchanged, `Clone` does not share the chain ID.
- Phase C, `txbuildercore`: `DelegationCandidates` drops a decommissioning candidate; down is more than 600 slots inactive.
- Phase C, `consolidator`: the target order — pinned first, then an eligible `alt_target` of a decommissioning or down target, else the draw; an alternative that is decommissioning, down, itself, unknown or without room falls through to the draw; a target inactive under an epoch does not lead to its `alt_target`; a consumable delegation on a decommissioning target is stale.

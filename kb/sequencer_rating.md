# Sequencer rating — choosing a delegation or tag-along target

> **LIVE** — built 2026-09-20, verified against the testnet with `proxi node seq_rating`. One rating per kind of target, computed wallet-side from the sequencer list the wallet already fetches; the node shows the same numbers on the monitor and the chain explorer (§8). **Tag-along**: a rank sum (§4), unchanged since 2026-10-19. **Delegation, since 2026-12-11** (`fix/delegation-rating`, release v1.9.3): no rank sum any more; each candidate is drawn in proportion to `2^(-cut/20) x capital factor`, the capital factor being the slope of the lottery curve of library upgrade 9 floored at 1 (§5). It replaces the rank sum over cut (x2), uptime and range fit of upgrade 9, which itself had replaced share x6, balance, DE ratio and the two liveness criteria.

## 1. Problem

A wallet that picks its target by price alone sends everything to the cheapest
sequencer. Today the wallet does not even agree with itself on what "price"
is: `proxi node consolidate` draws a delegation target in proportion to the
share the sequencer leaves, `proxi node delegate` draws inversely to the
sequencer's balance plus frozen coverage, `proxi node mine` draws uniformly
among those tolerating its cut, and the random tag-along target is uniform
among the active sequencers. Four different activity windows (1, 2, 3 or 6
slots) on top.

One rating, built from several criteria, softens the price signal instead of
removing it, and gives every picker the same notion of a good target.

For a delegation the user's view of 2026-12-11 sharpened this: the price is what matters to a delegator, softened only by where the capital is needed (§5), and every picker still shares one rule.

## 2. Data

One call, `/api/v1/get_sequencers` (`client.GetAllSequencerOutputs`), returns
the sequencer output of every sequencer chain in the LRB state, plus the LRB
transaction ID. Everything the rating needs is on that output:

| Fact | Where it is read |
|------|------------------|
| balance | amounts index 0, `Output.TokenBalance()` |
| frozen coverage | amounts index 2, `Output.FrozenCoverage(0)`: the cumulative total frozen by the delegations on this sequencer |
| share left to delegators | 1000 − `SequencerData.InflationProfitMarginPromille()`, in promille; 1000 when the output carries no sequencer data |
| minimum tag-along fee | `SequencerData.MinimumFee()` |
| last settled milestone | the slot of the output ID |
| transit count T | chain constraint, transition counter: +1 per transit, enforced by `chain()` |
| chain origin slot | chain constraint, origin slot: preserved by `chain()` |
| C1 | `LotteryC1` of the LRB supply, served beside the list |
| minimum sequencer balance and coverage | the ledger constants (`MinSequencerBalance`, `MinSequencerCoverage`) |

Nothing else is fetched. In particular the tippool's "last known sequencer
data" (`/last_known_milestones`) is no longer consulted by the pickers: it
reports milestones that may never settle, and a sequencer whose milestones
do not settle is not serving anyone.

## 3. Eligibility

A sequencer is a candidate when it is **active**: its sequencer output in the
LRB state is at most `activeSequencerSlots` = **5** slots older than the LRB,
and was not produced by a bootstrap transaction. Measured against the LRB slot,
not the wallet clock, so the answer does not depend on how far the node's LRB
trails real time. One constant, shared by every picker.

The bootstrap exclusion (2026-10-05): a bootstrap transaction is a milestone on
an explicit baseline, issued by a sequencer that sees no branches. One that
settles while the network is branching comes from a node that is stuck or runs
its clock ahead, and such a node cannot run a normal milestone, so its output in
the LRB state is recent without being activity. The node reads the flag off the
stored transaction (`api.ProducedByBootstrapTx`) and the sequencer list carries
it as `bootstrap`; `SequencerCandidate.Bootstrap` makes `Active` false.

For a **delegation** target more gates apply, all of them filters (`DelegationCandidates`, `WithinLotteryRange` in `ledger/txbuildercore/seq_rating.go`):

- it keeps a cut and leaves delegators something (0 < cut < 1000 promille): a target keeping no cut would be favoured for running at a loss;
- it is not decommissioning (`kb/seq_decommission.md`, phase C, since 2026-12-07);
- it can freeze: own balance at least the ledger's minimum sequencer balance, or own balance plus frozen coverage at least the minimum coverage of library upgrade 7 (`CanFreeze`);
- its `max_frozen` bound leaves room for the amount (`HasRoomFor`); a per-epoch count cap is checked for the drawn target only, which is dropped and the draw repeated when it is full;
- the delegation does not lift its capital (own balance plus frozen coverage) above C2 = 2·C1, the upper end of the lottery's efficient range, where half of what exceeds C2 is lost to the lottery. When no candidate stays within C2 all are kept, so a delegation is never left without a target.

There is **no price floor**: the consolidating wallet is a price taker (`kb/consolidate.md`), the delegation requires exactly what the drawn target leaves, and a dear sequencer is drawn less often, not never. `delegate.minimum_cut` is not read by any picker.

**Uptime is not a gate and not a criterion** (since 2026-12-11). A sequencer must be alive to freeze a delegation, and the activity gate above sees that; missed slots are the sequencer's own loss, since it earns no inflation while down. A target that goes down before freezing is re-delegated by the consolidator's tidy rules (`kb/consolidate.md`).

The one exception is `proxi node delegate`, whose `--cut` flag (default
`delegate.minimum_cut`, 900) fixes the cut the delegation is built with: a
target leaving less would never freeze it, so its picker drops those first.
That is a construction constraint of that command, not a policy.

A pinned target (a configured sequencer ID) bypasses the draw but not the
gates, except the C2 filter.

## 4. Tag-along rating

Given N candidates and M criteria, each criterion sorts the candidates and the
**rank** C(i, j) of candidate i by criterion j is its 1-based position in that
order, best first. Candidates equal under a criterion share the rank of the
first of them (competition ranking: 1, 2, 2, 4). The **rating** is the rank
sum

    R(i) = Σ_j W_j · C(i, j)

with the **price criterion weighing as much as all the others together**
(5), each liveness criterion at 2 and balance at 1. Until 2026-12-11 the
delegation target was rated the same way (§5 says why it no longer is); the
history below is from that time.

Weights are constants in the code, not a config key. Equal weights were the
first cut; on the testnet, nine sequencers of which five hold genesis-sized
balances, the balance and the frozen-to-balance ratio agreed on every
candidate and gave the five keeping 40% about 78% of the draws against 22%
for the four leaving everything. Doubling the price brought it back to a vote
the other two could not outnumber; with the two liveness criteria, which
agree with each other by construction (T = rate · life), the price keeps
that position at half the total weight. Smaller R is better.

Balance weighs half a liveness criterion since 2026-10-19. A sequencer's
balance grows with everything it earns, its own mining rewards included: on
take 1 a sequencer whose controller mined into it (full payouts addressed to
itself) led the rating on balance and on the DE ratio that a large balance
brings, about three times the balance of any other. Liveness is what a
delegator or a tag-along actually needs; balance stays as skin in the game,
at the lower weight. DE is left at 1: raising it with the others would hand
the same sequencer the weight back. Measured the same day, the change took
it from first to third in the delegation rating, behind two zero-cut
sequencers; in the tag-along rating, where every fee was equal, it stayed
first by one point.

Rank sums are scale free, so a balance in the billions and a share in
promille mix without units, and one absurd value moves its owner by one rank,
not by orders of magnitude.

### 4.1 Tag-along criteria

| j | Criterion | Order | W | Why |
|---|-----------|-------|---|-----|
| 1 | minimum fee | ascending | 5 | the price the wallet pays on every transaction |
| 2 | balance | descending | 1 | skin in the game; the only thing that costs a sequencer splitting into several identities |
| 3 | transit count, capped | descending | 2 | §4.2 |
| 4 | transit rate, capped | descending | 2 | §4.2 |

No share and no frozen coverage: neither means anything for a fee output. Liveness matters at
least as much here as for a delegation: a tag-along is delivered only by a
sequencer that keeps running.

### 4.2 Liveness criteria

Among the active sequencers, prefer those with the most experience of staying
alive. Both read off the chain constraint, which the ledger enforces, so a
wallet cannot be misled about them.

| Criterion | Order | Why |
|-----------|-------|-----|
| transit count T, capped at the median | descending | absolute experience: a chain issued that many milestones on the lineage now settled. Orphaned milestones do not count, they are not on the lineage. Restarting a sequencer on a new chain starts from zero |
| transit rate T / L, capped at the median | descending | experience relative to age: L = output slot − origin slot + 1, the chain's life in slots, both ends counted, so never zero. A chain created long ago and left idle ranks low here, a newcomer running all the time ranks high, which offsets the incumbents' lead in T |

The rate is uptime times milestone frequency, and the frequency follows the
network's load and the node's `sequencer.pace`; so does the count. Uncapped, a
node climbs both criteria by issuing milestones more often, which loads the
DAG: measured 2026-10-19, two sequencers running pace 3 and 4 against the
template's 12 led the count. Both are capped at **the median of the
candidates**: in the best-first order of N, the one in
position ⌊(N−1)/2⌋ (0-based), so of two the better one. Every candidate at
least as good as it ranks 1, the rest by position as usual, and each criterion
separates only the worse half: young or restarted chains on the count, chains
with gaps in their life on the rate.

A fixed cap does not work. Measured 2026-10-17 on the testnet, a quiet network
of two sequencers, the rate was 1.76 and 1.68 transits per slot; with ten and
more sequencers it is 8 to 10. A cap set for one regime either ties everyone
or ranks how busy the network was in the other. The median moves with the
network.

What it does not remove: the rate is over the chain's whole life, so an old
chain that lived through a quiet period carries a lower rate than a young one
born into a busy network, whatever their uptime. Compared as fractions,
`T_a · L_b` against `T_b · L_a` in 128 bits, no division.

The cost: a new sequencer ranks last on T for a long time. The linear draw
never leaves it out, and T/L lets one with full uptime rank first on the
other liveness criterion, but entry is slower than on price alone.

## 5. Delegation weight

Every eligible candidate (§3) gets a weight and is drawn in proportion to it:

    weight = 2^(-cut / 20) · capitalFactor(x)

**The price.** The cut is in promille (1000 − share left). Every 20 promille (`DelegationCutHalfLife`) halve the odds: cuts of 1, 10, 30, 40 and 50 promille weigh about 0.97, 0.71, 0.35, 0.25 and 0.18. The cut is the only thing that really matters to a delegator: a delegator earns the same per token at any target of the same cut, provided the target is alive to freeze the delegation, which §3 already demands. A half-life of 10 promille was considered and rejected as too steep: on the network of 2026-12-11 it gave the cheapest sequencer 27% of the draws and every 50-promille one under 1%.

**The capital factor.** x is the candidate's own balance plus frozen coverage, C1 = supply / 110 (`LotteryC1`), C2 = 2·C1. The factor is the slope of the lottery curve g (`kb/library_upgrade9.md`, Annex A) floored at 1:

| x | capitalFactor |
|---|---------------|
| up to C1/2 | 1 |
| C1/2 to C1 | 1/2 + x/C1, rising linearly to 1.5 |
| C1 to C2 | 1 |
| above C2 | left out by §3 |
| C1 unknown (0) | 1 |

The network wants capital redistributed into the lottery's efficient range, and new sequencers to grow by new delegations. Where g is steepest, just below C1, a delegation adds most to the target's weight in the lottery, so those sequencers weigh most. The floor at 1 keeps a newcomer with little capital, where g's slope is 1/2, from being punished for it. The factor is read at the capital before the delegation, so it does not depend on the amount; only the C2 filter does.

**Arithmetic.** Integer only, so every wallet and the node compute the same weights: the cut part is a table of 2^(32 − r/20) for r in 0..19, shifted right by cut / 20; the factor is fixed point with `CapitalFactorOne` = 2^16, its slope computed in 128 bits. The product is at most 1.5·2^48 and floored at 1, so no eligible candidate is ever left out and the total over any realistic list fits in an int64.

**Draw order.** Weight descending, ties by chain ID, so the list is the same on every wallet; the draw takes a `func(n int64) int64` (`rand.Int63n`) returning a ticket in [0, total).

**Shape**, computed on 2026-12-11 for a 10,000 PROX delegation, 20 of 42 active sequencers qualifying: the 1-promille sequencer 14%, a 5-promille one 12%, two others 10% each, cut-30 sequencers 5%, cut-40 4%, cut-50 3% each. Under the rank sum it replaced, the 1-promille sequencer drew 6% and a 40-promille one 9%, and a 5-promille one 2% for having missed 11 slots. The test `TestWeighDelegationTargets` keeps the shape, not the numbers: price first, a 10-promille sequencer just below C1 above a 1-promille newcomer, 50 promille under a fifth of the cheapest.

## 6. Tag-along draw

Candidates are sorted by R ascending, ties broken by chain ID so the order is
the same on every wallet. The candidate in position p (1-based) is drawn with
weight

    w(p) = N − p + 1

and probability w(p) / Σ w. Linear in position, positive everywhere, smallest
at the bottom.

Worked out: with 5 candidates the shares are 5/15, 4/15, 3/15, 2/15, 1/15.
For large N the quarters of the list take about 44%, 31%, 19% and 6%. That
is the shape the quartile idea (1/2, 1/4, 1/8, 1/8) was after, without its
two defects: with few sequencers a quartile is one sequencer taking half the
flow, and a flat bottom share pays every cheap extra identity the same
regardless of where it lands.

Both draws are re-made on every action: nothing is cached across ticks, and a
top-up re-rolls its target (`kb/consolidate.md`, tidying).

## 7. Call sites

| Picker | Draw |
|--------|------|
| `consolidator/delegate.go`, `SelectDelegationTarget` / `DrawDelegationTarget` (consolidator `random` delegation target) | delegation |
| `proxi/node_cmd/delegate/amount.go`, `chooseRandomSequencerForDelegation` (also used by `delegate/chain.go`), after the `--cut` and tag-along fee ceiling filters | delegation, through `DrawDelegationTarget` |
| `proxi/node_cmd/mine/mine_payout.go`, `pickDelegationTarget` (the miner's new delegation) | delegation, through `DrawDelegationTarget` |
| `consolidator/consolidator.go`, tag-along `random` | tag-along |
| `proxi/glb/profile.go`, `randomActiveSequencerID` (tag-along `random` of every other command) | tag-along |
| `proxi/node_cmd/mine/mine_payout.go`, the reward's tag-along target | tag-along |

The consolidator's stale-delegation check ("its target is not active") uses
the eligibility of §3, so a delegation is re-targeted under the same rule
that chose the target.

## 8. Where the code lives

The rating and the draws are pure functions in `ledger/txbuildercore/seq_rating.go` (`DelegationWeight`, `WeighDelegationTargets`, `DrawWeighted`; `RateSequencers`, `DrawSequencer` for tag-alongs) and the curve in `lottery_curve.go`: no client, no singleton, no I/O, unit tested directly. `proxi/glb` turns `/get_sequencers` into the candidate slice (`FetchSequencerCandidates`, `client.SequencerCandidates`), with C1 from the LRB supply and the minimum sequencer balance and coverage from the ledger constants.

`proxi node seq_rating` prints the delegation draw for a delegation of `--amount` PROX (default 10,000): the candidates in draw order with draw probability, cut, capital, capital factor, weight and, for information only, uptime and transit count, followed by the active sequencers not drawn and why, and the inactive ones. With `--tag_along` it prints the tag-along table, ranks, R and draw probability.

**On the node.** The chain explorer's sequencer view (`rating` column, `P% xF`, the capital factor shown when above 1; `sort=rating` is the draw order) and the monitor's sequencer list (`P%` column, weight and factor on hover) both come from `api.DelegationRatings`, which applies exactly the wallet's filters of §3 for a delegation of `api.RatingDelegationPROX` = 10,000 PROX, the consolidator's default delegation size (`consolidator.DefaultTargetSizePROX`, pinned equal by a test). The tag-along fee ceiling is the wallet's own and is not applied. The JSON object `rating` carries `position`, `probability`, `weight` (relative to a zero-cut sequencer with factor 1) and `capital_factor`; the rank sum it carried as `rating.rating` until 2026-12-11 is gone. The wallet computes its own, so nobody has to trust the node's policy.

The node still counts uptime (`api.UptimeCounter`) and serves it as `uptime` on `/get_sequencers`, shown by `proxi node seq_rating`; nothing rates by it. The monitor, which counted it only for the rating, no longer does.

## 9. Not done

- **Configurable weights.** The half-life and the curve are constants in the code, not config keys.
- **Uptime from history.** The tag-along rating's capped transit rate (§4.2) is the proxy for an average uptime the LRB state does not carry.

## 10. Documentation

- `kb/consolidate.md`: the "price taker" paragraph points here.
- Docs site `participate/delegate` and the consolidate page: one paragraph each on how a `random` target is chosen, in plain words (the site is a separate repo and a separate pass).
- `CLAUDE.md` kb index: one row, maintained by the coordinator.

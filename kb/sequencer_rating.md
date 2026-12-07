# Sequencer rating — choosing a delegation or tag-along target

> **LIVE** — approved and **built 2026-09-20**, verified against the testnet
> with `proxi node seq_rating`. Replaces the four wallet-side random target
> pickers (§6) with one rank-based rating computed from the sequencer list the
> wallet already fetches. Wallet-side only; a node endpoint is deferred (§8).
> **Liveness criteria added 2026-10-17**: the transit count and the transit
> rate capped at the candidates' median (§4.3), the price reweighted to as
> much as the rest together. **Transit count capped at the median too,
> 2026-10-19**: sequencers running the minimum pace led it without being any
> more alive (`kb/research/branch-bias.md`). **Balance halved against
> liveness, 2026-10-19**: each liveness criterion now weighs 2, balance and
> DE 1, the price as much as the rest (6 and 5); a sequencer mining into
> itself led the rating on its own rewards.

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

For a **delegation** target one more gate applies: it leaves delegators
something (share > 0), and it is not decommissioning (`kb/seq_decommission.md`,
phase C, since 2026-12-07). There is **no price floor**: the consolidating wallet
is a price taker (`kb/consolidate.md`), the delegation requires exactly what
the drawn target leaves, and the share is one criterion among five, so a
dear sequencer is drawn less often, not never. `delegate.minimum_cut` is not
read by any picker.

The one exception is `proxi node delegate`, whose `--cut` flag (default
`delegate.minimum_cut`, 900) fixes the cut the delegation is built with: a
target leaving less would never freeze it, so its picker drops those first.
That is a construction constraint of that command, not a policy.

A pinned target (a configured sequencer ID) bypasses the rating but not the
gates, exactly as today.

## 4. Rating

Given N candidates and M criteria, each criterion sorts the candidates and the
**rank** C(i, j) of candidate i by criterion j is its 1-based position in that
order, best first. Candidates equal under a criterion share the rank of the
first of them (competition ranking: 1, 2, 2, 4). The **rating** is the rank
sum

    R(i) = Σ_j W_j · C(i, j)

with the **price criterion weighing as much as all the others together**
(6 in the delegation rating, 5 in the tag-along one), each liveness criterion
at 2 and balance and DE at 1.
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

### 4.1 Delegation criteria

| j | Criterion | Order | W | Why |
|---|-----------|-------|---|-----|
| 1 | share left to delegators | descending | 6 | the price |
| 2 | balance | descending | 1 | skin in the game; the only stake-weighted component, and the only thing that costs a sequencer splitting into several identities |
| 3 | DE ratio = frozen coverage / balance | **ascending** | 1 | spreading: a high ratio means the sequencer is already crowded, carries more delegation transitions per slot, and has less of its own capital behind each delegated token. A delegator earns the same per token anywhere at the same cut, so the crowded one is not worth more |

The ratio is compared as a fraction, `frozen_i · balance_j` against
`frozen_j · balance_i` in 128-bit arithmetic, so no float and no division. A
zero balance ranks last under criteria 2 and 3.

Descending balance with ascending DE also keeps the two from being one
criterion counted twice.

Criteria 4 and 5 are the liveness criteria of §4.3, at weight 2 each.

### 4.2 Tag-along criteria

| j | Criterion | Order | W | Why |
|---|-----------|-------|---|-----|
| 1 | minimum fee | ascending | 5 | the price the wallet pays on every transaction |
| 2 | balance | descending | 1 | as above |
| 3 | transit count, capped | descending | 2 | §4.3 |
| 4 | transit rate, capped | descending | 2 | §4.3 |

No share, no DE: neither means anything for a fee output. Liveness matters at
least as much here as for a delegation: a tag-along is delivered only by a
sequencer that keeps running.

### 4.3 Liveness criteria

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

## 5. The draw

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

The draw is re-made on every action, as today: nothing is cached across
ticks, and a top-up re-rolls its target (`kb/consolidate.md`, tidying).

## 6. Call sites

| Picker today | Rule today | After |
|--------------|-----------|-------|
| `consolidator/delegate.go`, `selectDelegationTarget` | tippool activity within 3 slots, weight = share left | delegation rating |
| `consolidator/consolidator.go`, tag-along `random` | tippool activity within 3 slots, uniform | tag-along rating |
| `proxi/node_cmd/delegate/amount.go`, `chooseRandomSequencerForDelegation` (also used by `delegate/chain.go`) | LRB output within 6 slots, weight = max coverage − coverage | delegation rating |
| `proxi/glb/profile.go`, `randomActiveSequencerID` (tag-along `random` of every other command) | tippool activity within 1 slot, uniform | tag-along rating |

`proxi node mine` had its own picker (`chooseRandomAliveSequencer`, 2 slots,
uniform among those tolerating the miner's cut); it went with the treasury
loop when `proxi node consolidate` took over (`kb/consolidate.md` §5, on
`develop-take1`).

`consolidate`'s `activeSequencers()` and the `activeSequencerSlots`
constants in `glb` and `consolidate` collapse into the one in §3, kept
in the shared code (§7). The consolidator's stale-delegation check ("its
target is not active") uses the same eligibility, so a delegation is
re-targeted under the same rule that chose the target.

## 7. Where the code lives

The rating and the draw are pure functions in `ledger/txbuildercore`, beside
the other wallet helpers: the input is a slice of candidates (chain ID,
output slot, origin slot, transit count, balance, frozen coverage, share left,
minimum fee), the outputs
are the rated list in draw order with each candidate's ranks and R, and the
drawn one given a `func(n int) int`. No client, no singleton, no I/O, so the
ranking, the tie rules, the zero-balance case and the draw shape are unit
tested directly.

`proxi/glb` gets the one fetch that turns `/get_sequencers` into that
candidate slice, filtered by §3, so the four call sites are each a fetch plus
a call. `consolidate` keeps its `retry` around the fetch.

A read-only `proxi node seq_rating` prints the delegation table, or with
`--tag_along` the tag-along one: the candidates in draw order, best on top,
with their ranks, R and draw probability, followed by the active sequencers
leaving nothing and the inactive ones. It is the display half of the same
function and lets the rating be checked on the testnet without delegating
anything.

## 8. Not in this step

- **A node endpoint.** Not a wallet path, but the node shows the rating
  since 2026-09-21: the chain explorer's sequencer view carries a `rating`
  column (`N (P%)`, the rank sum and the draw probability, with a "sort by
  rating" checkbox) and the monitor's sequencer list a `P%` column (the list
  ordered by sequencing capital since v1.8.2p2), both from `api.DelegationRatings` over every sequencer in the LRB
  state, the same `RateSequencers` the wallet runs. The wallet keeps
  computing its own, so nobody has to trust the node's policy.
- **Uptime from history.** An exact "average uptime" criterion needs history
  the LRB state does not carry. The capped transit rate (§4.3) is its proxy
  from what the chain constraint does carry; a node keeping a per-sequencer
  activity series could replace it.
- **Configurable weights.** See §4: constants in the code.

## 9. Documentation

- `kb/consolidate.md` §2.4b: the "price taker" paragraph becomes a pointer
  here (the draw is no longer proportional to the share left, and
  `delegate.minimum_cut` is read again).
- Docs site `participate/delegate` and the consolidate page: one paragraph
  each on how a `random` target is chosen, in plain words (the site is a
  separate repo and a separate pass).
- `CLAUDE.md` kb index: one row.

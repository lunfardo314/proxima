# Library upgrade 9: the branch lottery

> **SPEC, not built in this form.** Draft of 2026-11-30, revised 2026-12-01 after an outside review: eligibility proportional to capital, one draw for admission and ranking, capital fields reset on a key change and weighed at the reading transaction's epoch, a cap from the parent's state, quiet sequencing driven by waiting work, a gate that opens as participation falls and with every empty slot. The activation slot is set after the revision is built and rehearsed. A library upgrade with node and sequencer changes switched on at the same slot. No new EasyFL symbol. Builds on shared coverage (`kb/shared_coverage.md`, release v1.8.2). Read before touching the branch bonus, branch validity, the score's tie-break term, the sequencer's branch and milestone policy, or the sequencer rating.

## Summary

Every slot, sequencers each produce a branch, and one of them becomes part of the agreed history; its sequencer receives the branch bonus. This upgrade changes who may branch, how the winner is chosen, and what it earns.

1. **Eligibility in proportion to capital.** A branch is valid only if its sequencer's VRF draw for the slot falls below a threshold proportional to the sequencer's capital passed through an **efficiency curve**. About 12 branches a slot are expected when 81% of the supply takes part, whatever the number of sequencers. The gate opens as participation falls below 80% and is gone at 60%; it doubles with every slot left without a branch and is gone after four. The bootstrap chain may always branch, as the network's fallback.
2. **Fixed bonus on top of chain inflation.** The winning branch's sequencer output carries exactly its one slot of chain inflation plus 1 PROX. Bids are gone. Winning never costs the winner anything (invariant D10 of `kb/dag_semantics.md`).
3. **The Nxt principle.** Among the eligible branches equal on shared coverage, the one with the smallest draw relative to its weight wins: the same draw admits and ranks. Each sequencer wins close to its share of the curved capital (within about 2%), and splitting a holding does not pay inside the curve's range.
4. **Capital is fixed before the draw is known.** The capital a branch weighs with is read from fields the ledger checks, fixed before the slot's random input exists, weighed at the branch's own epoch, reset when the chain moves to another key, and capped by the chain's capital in the parent branch's state.
5. **Capital enters early.** A sequencer's capital enters a slot through a milestone stamped by tick 102 (R1, R2), leaving the others time to take it in.
6. **Quiet sequencers.** A sequencer with nothing to process issues only two milestones in a slot, whatever its eligibility, so its pattern reveals nothing about its draws.

Finality, branch health and the choice of the final history are unchanged.

## 1. Background

- **Slot, tick:** a slot is 10.24 seconds, 128 ticks. A sequencer issues **milestones** during a slot and may issue a **branch** at the slot boundary; branches of one slot that continue the same branch of the previous slot (their **parent**) are **siblings**.
- **Coverage and health:** the capital of the parent's state a branch's past cone consumes. A branch is healthy above 7/12 of the supply; only healthy branches advance the latest reliable branch (LRB).
- **Score:** sequencers build on whatever gives their next milestone the biggest score, the adjusted coverage of `kb/dag_semantics.md` §1.7, plus a tie-break term. Under shared coverage a branch's own delta counts only the content that chains holding more than half of what the parent consolidated took in; siblings that took in the slot's public content tie, and the tie-break term decides.
- **Capital of a sequencer:** its own balance plus the coverage frozen with it by delegations. Chain inflation of capital A is A / (M0 + slot) a slot, M0 = `minimumInflatableAmount0` ≈ 30.3M: about 10% a year.
- **The seed of a slot** is the VRF output of the parent branch; a branch's own VRF proof is over the seed and the slot, under the key that signs the branch. The seed of slot s is public from the parent's publication, early in slot s−1.
- **Key changes** (library upgrade 5): a sequencer chain may move to another key only in a slot divisible by 60 (`constControllerChangeSlots`).
- **The bonus rules in force today** (introduced by library upgrade 7; upgrade 8, the latest active, did not change them): sequencers bid a bonus of 1 mote to 5 PROX, sealed by commit and reveal; tied branches are ordered by σ·u − B; the bonus is paid instead of the winner's chain inflation.

## 2. Assumptions

Every guarantee below is argued against these, not against today's network:

- **The attacker** controls any share α of the capital, split over any number of chains, with any software and any number of keys; sees all public data at once and computes its own draws for any situation; publishes when it likes, to whom it likes, conflicting transactions included; may create content honest sequencers cannot take in; moves its own tokens between its chains freely (delegated coverage only as fast as delegations move).
- **The ledger** gives one VRF value per key and input (RFC 9381), counts delegated coverage once (the frozen-coverage bound), and keeps every token in one chain at the end of a slot.
- **Honest sequencers** hold most of the capital and run the reference rules; participation stays above 7/12 of the supply. Where the design relies on shared coverage, the attacker holds less than half of what the parent consolidated (less than 7/24 of the supply suffices, given a parent that consolidated at least 7/12).

If an assumption about the attacker fails, the bonus is what is affected: who collects it and which of the slot's transactions survive among siblings, which share their history. Participation below 7/12 stops the LRB, with or without this upgrade.

## 3. The rules

### 3.1 Eligibility (ledger)

Let U be bytes 0-7, big-endian, of the VRF output of the branch's stem proof (`vrfProofToHash`), u = U / 2^64 its value in [0, 1), x the branch's lottery capital (3.3), g = g(x) its curved weight and C1 the lower end of the range (3.5). A branch is valid only if

    u · C1 < τ · g,        τ = 0.14

computed in integers exactly as Annex A specifies, with τ = 0.14 when participation is at least 80% and no gap precedes the branch (below). The same U ranks the eligible branches (3.5): the gate admits the branches whose U/g is below a threshold, and the smallest U/g wins.

- **Participation opens the gate.** p is the parent's participation, its stem's total coverage over twice its supply (`TotalCoverage` / (2·`TotalSupply`), a value the parent's stem carries; in steady state the total coverage is about twice a slot's coverage delta). For p ≥ 0.8, τ = 0.14; for 0.6 < p < 0.8, τ = 0.14 · 0.2 / (p − 0.6), so 0.28 at 70% and 0.56 at 65%; for p ≤ 0.6 there is no gate: every branch is eligible, as before this upgrade.
- **Gaps open the gate.** With d the number of slots without a branch between the parent and the branch (the branch's slot less the parent's, less one), the threshold is multiplied by 2^d; for d ≥ 4 there is no gate. A run of empty slots therefore ends within four slots whatever the draws, the weights or the software, the bootstrap sequencer running or not.

- **Expected branches:** τ·G/C1 a slot, G the summed weight of the online chains, whatever the number of chains or how the capital is split (while τ·g ≤ C1 for each chain). A chain above about 7·C1 is always eligible.
- **The bootstrap chain is exempt.** It may branch in every slot and ranks by U/g like any other; when it is not eligible by the formula it ranks below every branch that is, so it wins only a slot no other eligible branch reaches. It keeps the network alive at genesis, where it is the only chain, and in any slot where nobody else is eligible; it gains nothing beyond those slots. The first branch after genesis, the bootstrap chain's, distributes the initial supply.
- **Weight 0 means no branch** while the gate applies, for every other chain: a new chain, a chain after a key change and a chain whose capital fields are not mature (3.3) cannot branch until they are, and neither can the previous winner (sit-out, 3.3).
- **No gate** (p ≤ 0.6, d ≥ 4) admits every branch, weight 0 included; the ranking (3.5) still orders them, weight 0 last.
- **Activation in two phases.** The gate applies from slot X + 2; the capital fields are enforced from slot X (5.3).

### 3.2 The bonus (ledger, D10)

The sequencer output of a branch carries **exactly** one slot of chain inflation on its predecessor's inflatable amount **plus 1 PROX**. It may not waive the chain inflation (a non-branch transition still may mint 0). No other output of a branch carries the bonus. The sealed bid of upgrade 7 is removed. This is invariant D10 of `kb/dag_semantics.md`: winning never costs the winner. Until this upgrade the ledger paid the bonus instead of the chain inflation.

### 3.3 Capital fields (ledger)

**What they are for.** Eligibility and the lottery depend on how much capital a sequencer has. That value must be:

- **checked by the ledger**, so that a sequencer cannot claim more than it has;
- **fixed before the draw is known**, so that nobody can add capital to a chain, or move the chain to a better key, after seeing the draws (4.4);
- **readable from the branch transaction itself**, without searching the ledger state (invariant D9).

For this, every sequencer output carries three small fields. The sequencer writes them and the ledger checks them. Together they record how much capital the chain had at the two most recent moments it entered a new slot, and whether it won.

**The weight of an output.** w_t(o), the weight of a chain output o read by a transaction of slot t, is its balance plus its frozen coverage at the epoch offset of slot t: the cell of the output's frozen-coverage vector for the number of the chain's delegation epochs between the output's slot and t (`frozenCoverageAt`, 0 beyond the vector). A freeze that ran out before t, even while the chain was inactive, no longer counts.

**The three fields.** They are elements 1, 2 and 3 of the sequencer output's extension tuple (the tuple at `seqExtensionConstraintIndex`, 6):

- **e1 (8 bytes): the capital the chain had when it entered the current slot,** the weight of the output it came from, read by the entering transaction.
- **e2 (8 bytes): the same value one step earlier,** from the last slot before the current one in which the chain was active: the previous slot's e1, carried forward. On a branch, e2 holds instead the branch's lottery capital (below), so that eligibility and the lottery read it from the branch itself.
- **f (1 byte): 1 if the chain entered the current slot through its own branch,** which means that this sequencer won the previous slot; otherwise 0.

**How they are filled in.** Let P be the output a sequencer output consumes from its own chain (its chain predecessor), t the slot of the transaction:

| the new sequencer output is | e1 | e2 | f |
|---|---|---|---|
| the first output of a new chain | 0 | 0 | 0 |
| locked to another key than the one signing the transaction (a key change) | 0 | 0 | 0 |
| the first in a new slot, and a branch | w_t(P) | the lottery capital: min(P.e1, P.e2, w_t(P)), or 0 when P.f = 1 | 1 |
| the first in a new slot, and an ordinary milestone | w_t(P) | P.e1, or 0 when P was produced before slot X | 0 |
| a later milestone in the same slot | copied from P | copied from P | copied from P |

So the values are set once, when the chain moves into a new slot, and then copied unchanged through the rest of that slot. A branch's own e2 is never carried forward: the chain's next entry into a slot takes e1, not e2.

**The lottery capital** of a branch extending P (its chain predecessor, rule R2) is

- **min(P.e1, P.e2, w_t(P))** when P.f = 0: the smaller of the chain's capital at its last two entries into a slot, and no more than it holds now;
- **0** when P.f = 1: the chain won the previous slot and sits out this one.

Taking the smallest value means that capital moved into the chain recently does not count yet, while capital moved out lowers the weight at once, within the slot too. A chain therefore cannot raise its weight once the draw is known.

**Example.** A chain enters slot 100 with 1.0M PROX, so its outputs in slot 100 carry e1 = 1.0M. During slot 100 it receives a new delegation of 0.5M. It enters slot 101 with 1.5M, so its outputs in slot 101 carry e1 = 1.5M and e2 = 1.0M. Its branch at the start of slot 102 extends one of those outputs and has capital min(1.5M, 1.0M, 1.5M) = 1.0M. The new delegation counts from the branch after that. Had 0.3M left the chain during slot 101, w_t(P) = 1.2M, and the capital would still be 1.0M; had 0.8M left, it would be 0.7M.

**Key change.** An output locked to another key than the transaction's signer carries zeros (row 2), and the chain counts as new: weight 0 for the branch of the next slot, and for the one after (its first entry sets e1, but e2 is still 0). Its new key first weighs in the branch of the third slot, whose seed is the VRF output of a branch published after the key was chosen (4.4).

**Outputs from before the upgrade.** The ledger checks the fields from slot X. An entry whose predecessor was produced before X takes e2 = 0 (row 4), so a chain returning after X with an old output needs two entries before it weighs, like a new chain; a predecessor without the fields reads as zeros.

**Size and layout.** The three fields add 17 bytes to each sequencer output. Element 0 of the tuple, the bid commitment of upgrade 7, stays in place and is no longer used.

**Sit-out.** The sequencer whose branch won slot s−1 has weight 0 in slot s: it cannot branch in slot s, and it competes normally again from slot s+1. The random input of every draw of slot s is that winning branch's VRF output, which its sequencer knows first, while it can still withhold the branch; with weight 0 in slot s, its own draw for slot s gives it no reason to. Only one sequencer sits out in a slot, and the sit-out lapses after a slot with no branch (the chain then enters through an ordinary milestone). The bootstrap chain sits out like any other, which, with its exemption from the gate, makes it the fallback of the slot.

### 3.4 Capital enters early (ledger)

- **R1:** a milestone stamped after tick 102 (the pre-branch zone) must extend a milestone of the same slot, not the sequencer's own branch.
- **R2:** a branch must extend a non-branch milestone of the parent branch's slot or later.
- The bootstrap chain is exempt from R1 and R2.

R1 and R2 constrain timestamps, not delivery: that the others have time to take the capital in is a goal the rehearsal measures, not a guarantee.

### 3.5 The curve and the lottery term (ledger and node)

    C1 = ⌊S / 110⌋, C2 = 2·C1                    S the supply on the parent's stem
    g(x) = x · (1 − κ + κ·x/C1)     x ≤ C1        κ = 1/2
    g(x) = x                        C1 ≤ x ≤ C2
    g(x) = (1 − κ)·x + κ·C2         x ≥ C2

    T = σ · g / (g + u · C1)                      σ = constBranchTieBreakSigma = 10 PROX

- **The curve and the efficient range** are explained in Annex B.
- **The curve is in the ledger,** since the gate needs g. The parent's supply is the branch's own stem supply less the slot's inflation; capital and C1 are taken in units of 2^20 motes (Annex A).
- **The ranking:** the larger T first, which is the smaller U/g. Equal T: compare U_a·g_b with U_b·g_a in 128 bits (the smaller U/g first), then the smaller U, then the transaction ID. T lies between 0 (g = 0) and σ (U = 0); a branch at the eligibility boundary has T close to σ/(1+τ) = 8,771,929 motes whatever its weight (the quantization of Annex A moves it by a few motes), so eligible branches have T above about that value.
- **In the score,** T replaces upgrade 7's σ·u − B as the baseline branch's tie-break term. When two scores are equal, the lottery ranking above decides between branches, then the transaction ID.
- **The cap from the parent's state (node).** Siblings may carry conflicting histories, and an entry may re-attach its own chain's milestones of earlier slots that are not in the parent's state (a sequencer does so after a lost branch race, `kb/research/split_slots.md`). A chain could then spend a plain output privately in several chains and have each sibling count it. So every node caps a branch's lottery capital by the weight of the chain's output in the parent branch's state, a point lookup by chain ID (allowed by D9): x' = min(x, w_t(Q)), Q that output, 0 when there is none. A branch that passes the ledger's gate with x but not with x' ranks below every branch that passes with x'; the ranking uses x'. The sum of x' over all siblings is then bounded by the parent's state.
- **In slots X and X+1,** before the gate applies, tied branches are ordered by U alone.

### 3.6 Pruning across gaps (consensus)

A branch commit prunes the spent transaction records of every horizon slot from the previous branch's to its own (today: one slot, branch slot − 60), so a slot without a branch leaves nothing behind in the committed state.

### 3.7 Sequencer behaviour (reference sequencer `v3`)

- **Branching:** branch only when eligible (3.1, with the capped capital of 3.5) and above the minimum size. The bootstrap sequencer branches in every slot. `produce_branches` becomes a no-op (read, ignored with a warning).
- **After a slot with no branch:** an eligible sequencer branches from its own milestone of the parent's slot (R2 allows it).
- **Quiet sequencers.** In slot t a sequencer is **quiet** when it has no tag-along or delegation request waiting at its first move, whatever its eligibility. A quiet sequencer issues:
  1. **entry** at tick 9: extends its chain and endorses the branch;
  2. **vote**, once, in the pre-branch zone: extends its chain and endorses the heaviest milestones it holds;
  3. **if it is eligible for slot t+1:** a final milestone and its branch, at the end of the slot.

  A sequencer below the soft bound of upgrade 7 (less than 20,000 PROX of its own and less than 100,000 PROX of coverage, `QualifiesForBranch`) is kept out of the pre-branch zone, so its vote goes out by tick 102; the bound itself is unchanged.

  It turns into a full sequencer for the rest of the slot as soon as a tag-along or delegation request arrives, or when its entry is not in the past cone of the leading milestones by the time the zone opens. Since quietness depends on the waiting work and not on the draws, the pattern of a quiet sequencer shows nothing about its eligibility until its final milestone and branch at the end of the slot. A quiet sequencer publishes no flag or other declaration of being quiet: nothing would read it, its pattern shows it anyway, and a self-declared value invites trust it does not deserve. A config key `sequencer.never_lazy` (default `false`) set to `true` keeps the sequencer full in every slot.
- **Synced:** a node reports synced while the latest branch is at most two slots old.

### 3.8 Wallet, consolidator and rating

- **Delegation rating** (`kb/sequencer_rating.md`), simplified to three criteria, ranked and summed with weights as today (a rank sum, the smaller the better):

  | Criterion | Better | Weight |
  |---|---|---|
  | **cut**: the share of the delegation's chain inflation the sequencer keeps (`InflationProfitMarginPromille`) | smaller | 2 |
  | **uptime**: N / 360, N the number of the last 360 slots in which the sequencer had an ordinary milestone (not a branch) in the agreed history | larger | 1 |
  | **range fit**: the marginal efficiency (g(x + d) − g(x)) / d of the planned delegation d at the target's capital x (3.5) | larger | 1 |

  - **A cut of 0 is excluded:** a sequencer keeping nothing is not a candidate, so that the rating does not encourage running at a loss.
  - **The cut weighs as much as the other two together,** the rating's existing principle: price first.
  - **Uptime is counted by the node** over the last 360 slots, not the last 360 branches: slot t counts when the state committed by a branch on the latest reliable branch's lineage holds the sequencer's output produced by an ordinary milestone of slot t (one point lookup per branch and sequencer). Milestones that were orphaned do not count; a quiet sequencer's entry does. A slot without any branch counts as missing for every sequencer alike, so it does not change the ranking. The value is served with the sequencer list (`get_sequencers`); the wallet only reads it.
  - **Removed:** balance, the frozen-to-balance ratio, the transit count and the transit rate.
  - **The tag-along rating** is unchanged.
- **Placement** (consolidator, `proxi node delegate`, miner rewards, all through `SelectDelegationTarget`): no delegation that takes its target above C2 unless no other target is active; delegations with a target above C2 are re-delegated one at a time at the end of their freeze window, never breaking a freeze.
- **Sequencer:** capping its own size uses the existing `max_frozen` setting (about C2 minus its own balance). `proxi node seq info` shows the capital against the range, the marginal efficiency and the chance of eligibility per slot; `proxi node seq set-params --bonus` is ignored.
- **Node monitor** (`api/monitor`, the sequencer table):
  - **added:** total sequencing capital (own balance plus frozen coverage), the share of it that is delegated (frozen coverage / capital, in %), and uptime in % (the rating's N / 360);
  - **removed:** balance, bonus asked (meaningless once the bonus is fixed) and the number of delegations;
  - **kept:** name, chain ID, P% (the draw probability as a random delegation target), coverage delta, last active;
  - **sorting:** by capital, largest first (the default), or by the delegation rating.

## 4. Rationale and analysis

Figures marked *illustration* come from simulations; no rule depends on them.

### 4.1 The Nxt principle

The model is S. Popov, *A Probabilistic Analysis of the Nxt Forging Algorithm*, Ledger 1 (2016) 69-83, doi 10.5195/ledger.2016.46. Nxt's rule is that the smallest U/b wins, U uniform and b the participant's weight, and that only participants below a target take part. The paper's Exp-algorithm (the smallest |ln U|/b wins) gives each participant exactly its share of the weight, but needs a logarithm.

The upgrade uses Nxt's rule on curved weights g(x), with the target as the eligibility gate: the same U admits a branch (U/g below the threshold) and ranks it (the smallest U/g wins). It needs only multiplication, so the ledger checks it exactly with the symbols it has. The cost is that shares are not exact: a participant's share is close to, not exactly, g/G.

*Illustration* (τ = 0.14, 59 chains of 1.5·C1 and the owner's chains, 200,000 slots; ratio of the owner's share of wins to g/G): one chain of 2·C1 1.02; the same split into two of C1 0.99; four chains of C1 0.99; one chain of 4·C1 1.01; two of 2·C1 1.01. Deviations are within about 2%, and splitting is neutral or slightly penalised, where a gate independent of capital rewards it (4.4).

*Illustration,* a concentrated network: 20 sequencers holding 70% of the supply, each holding 0.85 times the next larger one, the largest 12·C1 (sit-out not simulated):

| rank | share of capital | curved weight g/G | share of wins |
|---|---|---|---|
| 1 | 15.6% | 12.9% | 13.6% |
| 2 | 13.3% | 11.3% | 11.6% |
| 5 | 8.2% | 7.6% | 7.6% |
| 11 | 3.1% | 4.0% | 3.8% |
| 20 | 0.7% | 0.8% | 0.7% |

The curve moves about 2 points from the largest sequencers to those in the range. Nxt's rule gives the largest about 5% more than their curved weight, a bias that grows with the share: the price of multiplication instead of a logarithm. Splitting such a sequencer into in-range pieces still gains far more through the curve (4.4).

### 4.2 Eligibility in proportion to capital

**Purpose:** every qualifying sequencer branches every slot today, about 60 branches a slot, all but one orphaned after every node attached, scored and gossiped them. A gate admitting each chain with a fixed chance would let the branch count grow with the number of chains (a third of 30,000 sequencers is 10,000 branches a slot) and make empty slots depend on how many chains are online. In proportion to capital, the expected count is τ·G/C1 whatever the number of chains, and an attacker splitting its capital over many chains gains no branches.

**Empty slots.** A slot has no eligible branch with probability Π(1 − τ·g_i/C1), at most e^(−τ·G/C1), over the online chains, independently from slot to slot. With τ = 0.14:

| network | expected branches a slot | one empty slot every |
|---|---|---|
| 60 equal chains, 81% of the supply online | 12.5 | 140 days |
| 200 equal small chains, 81% online | 9.0 | 29 hours |
| 60 equal chains, 50% online | 7.4 | 7.5 hours |
| 20 equal sequencers (3.85·C1 each), 70% online | 8.2 | 4 days |
| 30 equal sequencers (2.57·C1 each), 70% online | 9.6 | 12 days |
| 20 sequencers, concentrated (the largest 12·C1), 70% online | 7.6 | 122 days |
| 30 sequencers, concentrated (the largest 11.6·C1), 70% online | 7.6 | 41 days |

Many small chains do worse because the curve weighs capital below C1 less than itself; with 20-30 sequencers each is above the range and loses half of what exceeds C2, so G is about 55-70·C1 at 70% participation. Concentration helps: a chain of 12·C1 is eligible in 98% of slots. τ is set against a design point of about 60 chains with 81% of the supply online; a slot no other chain reaches goes to the bootstrap chain while it is online (3.1).

**Low participation.** With a fixed τ = 0.14, empty slots become frequent as participation falls, just when the network can least afford them (branches a slot / one empty slot every):

| participation | 20 equal | 30 equal | 60 equal | 20 concentrated |
|---|---|---|---|---|
| 75% | 8.6 / 9 days | 10.0 / 22 days | 11.6 / 44 days | 8.0 / never |
| 70% | 8.2 / 4 days | 9.6 / 12 days | 10.8 / 17 days | 7.6 / 122 days |
| 65% | 7.8 / 56 hours | 9.2 / 7 days | 10.0 / 7 days | 7.2 / 11 days |
| 60% | 7.4 / 30 hours | 8.8 / 4 days | 9.2 / 65 hours | 6.7 / 66 hours |

With τ opening below 80% participation (3.1):

| participation | τ | 20 equal | 30 equal | 60 equal |
|---|---|---|---|---|
| 80% | 0.14 | 9.0 / 17 days | 10.4 / 39 days | 12.3 / 116 days |
| 75% | 0.19 | 11.4 / 8 years | 13.3 / 14 years | 15.4 / 17 years |
| 70% | 0.28 | 16.4 / never in practice | 19.2 / never in practice | 21.6 / never in practice |
| 65% | 0.56 | 20, all | 30, all | 40 / never in practice |
| 60% | no gate | 20, all | 30, all | 60, all |

The opening overshoots: at 70% it doubles the branches. It is bounded by the behaviour before this upgrade, every qualifying sequencer branching, and it applies exactly when the network needs every chance of a healthy branch. Below 7/12 (58.3%) the LRB stops whatever the gate, so a gate gone at 60% gives the network every branch it can have just above that line. The participation is read from the parent's stem, a value a transaction carries (D9). An attacker can lower it only by withholding its own capital, which opens the gate towards the behaviour before the upgrade; it can raise it only by taking part. The total coverage is smoothed over the last few slots, so it follows an outage two or three slots late, and it counts all consolidated value, payments included: for a healthy parent it is close to the online capital.

**Gaps and liveness.** After a slot without a branch every chain draws again on the same parent, so empty slots are independent, but the parent's participation does not change with them. The doubling per empty slot (3.1) makes a second empty slot far less likely than the first, and four in a row end the gate: the network then branches as before the upgrade. This bounds every way of losing slots, with at least 7/12 of the capital taking part:

- runs of unlucky draws: each empty slot doubles every chain's chance;
- weight 0 everywhere at once, as after many chains change keys in the same window, with the bootstrap sequencer down: at most four slots;
- a fault in the gate's arithmetic or its constants: at most four slots in every five, still a branch every few slots, until a corrected library is released;
- the bootstrap sequencer down: no effect beyond its fallback role.

The doubling reads only the branch's slot and its parent's, so it needs no state and no new symbol. A group could try to force it by keeping its eligible chains silent, but a gap needs every eligible chain silent, honest ones included.

**Operations.** The monitor shows empty slots and the gap since the last branch; an alert fires on a gap of two slots. The first check is the bootstrap sequencer, the fallback of single empty slots; a gap reaching four slots repeatedly points at the gate itself, which only a library upgrade can correct, and which the doubling keeps from halting the network meanwhile.

**An empty slot costs one slot.** Slot s has no branch; no milestone can be issued in it (nothing in the slot to endorse, and bootstrap transactions start only when the LRB lags 3 slots). In slot s+1 each sequencer has a fresh draw on the same parent, and the eligible ones branch from their final milestones of slot s−1, carrying the delta the missing branch would have had. The cost is one slot of latency and one slot of chain inflation and bonus not minted, for everyone alike. Two empty slots in a row are rare (each doubles the chances of the next), and after four the gate is off; bootstrap transactions remain the fallback for an LRB lagging three slots, as today.

### 4.3 The bonus

**Shape: a flat 1 PROX.** The mint is fixed, about 3.08M PROX a year, whatever anyone does. It is a large reward while the supply is small and becomes small as mining grows the supply, paying the most when the network most needs sequencers to commit. The chain-inflation **cap** below is what the whole supply would earn in one slot of chain inflation (supply simulated from the mine schedule, a transit every slot, and chain inflation on 90% of the supply at 95% uptime):

| date | supply | cap, PROX a slot | 1 PROX / cap | a year / supply |
|---|---|---|---|---|
| Dec 2026 | 103M | 3.35 | 29.9% | 3.00% |
| May 2027 | 327M | 10.22 | 9.8% | 0.94% |
| Dec 2027 (mining ends) | 1,047M | 30.97 | 3.2% | 0.29% |
| Feb 2029 | 1,144M | 30.63 | 3.3% | 0.27% |

A ramp from 0.4 to 4 PROX over the mining period was the alternative: 11-18% of the cap throughout, about 12M PROX a year after mining.

**On top of chain inflation.** Each sequencer earns one slot of chain inflation each time its chain enters a new slot; the winner's entry is its branch. Paying the bonus instead of that inflation made a win cost the winner one slot of inflation on its whole capital, whose delegators' share it had already prepaid. At the end of mining a sequencer of 31M PROX would forgo 0.93 PROX by winning; a larger one would lose.

### 4.4 Capital, keys and the curve

**The capital lag.** A sequencer knows its draw for slot s during slot s−1, and a group of chains can compute its draws conditional on winning the slot before. Capital read at entry into s−1 could be moved during s−1 into the chain that drew best. min(e1, e2) is fixed before the parent's VRF output exists, and w_t(P) only lowers it: capital moved in later cannot raise it, capital moved away lowers it at once, and a freeze that ran out is not counted again. The fields count slots of activity, so an empty slot zeroes nothing.

**Key changes.** The draw is the VRF output under the key that signs the branch, and the seed of slot 60k+1 is public during slot 60k, the slot in which a chain may move to another key. Without a rule, a chain could try keys during slot 60k for one that draws well on that seed and keep its capital; a holder of J chains could fix in advance a run of wins over slots 60k+1 to 60k+J. With the fields reset on a key change, the new key weighs only from the branch of slot 60k+3, whose seed comes from the branch of 60k+2. To know that seed when choosing the key, the holder would have to win both slots 60k+1 and 60k+2 with its other chains, with probability about α², and choose the key on that bet. A chain that changes its key cannot branch for two slots. The rule covers new chains the same way: a new chain's key is chosen when seeds are public, and the chain weighs only from its third slot. The same hole exists in today's σ·u − B tie-break; only a ledger change closes it.

**The cap from the parent's state.** The ledger checks the fields over one chain's own history, which siblings need not share. If an entry may re-attach unpublished milestones of earlier slots, an output spent privately in k chains could be counted in k siblings. The parent's state holds exactly one output per chain, own balances are disjoint and a live freeze counts for one target, so with every branch's capital capped by its chain's output in that state the total over all siblings is at most the parent's total weight. Requiring every entry to start from the parent's state would give the same bound, but would forbid the recovery of left-out milestones after a lost branch race.

**Splitting and merging** (the curve's efficiency, Annex B). Since each chain wins close to its share of the curved weight, the change in total chance when capital A+B splits into A and B follows the sign of g(A) + g(B) − g(A+B):

| capital | 0.25·C1 | 0.5·C1 | C1 | 1.5·C1 | 2·C1 | 3·C1 | 4·C1 |
|---|---|---|---|---|---|---|---|
| gain from splitting in halves | −10% | −17% | −25% | −12.5% | 0 | +20% | +33% |

Below the range merging or attracting delegations pays, inside it nothing does, above it splitting or shedding delegations pays. The gate adds nothing to this: a split chain's pieces are admitted in proportion to their weight, as the whole would be (4.1). A width factor of 2 is the smallest with which any holding of C1 or more can be cut into in-range pieces.

**The range.** It is a fraction of the supply, so the number of sequencers does not depend on it: with every sequencer in [S/k, 2S/k] and a share p of the supply participating, there are between p·k/2 and p·k of them. k = 110 gives 47-105 sequencers at p = 0.85-0.95, likely the lower part (each sequencer costs a machine), the target being 50-100 throughout the mining period. The range is 0.90-1.81M PROX at 100M supply and 10-20M at 1.1 billion.

### 4.5 What the lottery guarantees

- Shares within about 2% of g(x)/Σg among the branches compared as equal, for any distribution (4.1).
- The sit-out adds at most b²/(1+b) of the slots as a reason to split, for a share b: under 0.05 percentage points for an in-range sequencer.
- **Seed suppression.** A sequencer whose branch would win slot s−1 can withhold it, so that the runner-up's VRF output becomes the seed of slot s: a choice between two seeds, not of an arbitrary one, at the cost of the certain 1 PROX. With the sit-out, its own draw for slot s plays no part; its group's other chains can gain only if their draws under the runner-up's seed promise more than one award beyond publishing, which needs an excellent draw at slot s and further wins after it. For a group winning a slot with probability α (its share of the curved weight of the eligible chains), that is rare when α is well below 1/2. Goals other than the bonus are not bounded by this argument.
- Moving tokens between own chains to follow the draws pays only after two own wins in a row: order α³.
- Duplicate branches of one chain, and chains sharing a key, give no extra draw: one key, one parent and one slot give one U.
- **The band:** T is at most σ = 10 PROX, so it can overturn a shared-coverage lead below σ, not exactly in proportion to g. Exactness holds for exact ties of shared coverage, which complete siblings have.

### 4.6 Why quiet sequencing, the vote and R1/R2

- **Quiet, by the waiting work:** most sequencers have nothing to process in most slots, and a full sequencer's stream of milestones costs every node attachment and gossip. A trigger depending on eligibility would publish, a slot or two ahead, which chains cannot branch, and so which few can: the targets of a denial of service. Driven by the waiting work, the quiet pattern says nothing about the draws.
- **The vote:** under shared coverage, content counts only if a majority of capital has a latest milestone containing it. With most capital quiet and stopping at its entry, most content would count as not shared, every sibling would tie, and the lottery would choose among incomplete branches too. The vote makes each quiet chain's latest milestone contain the consolidated slot.
- **Reverting:** a milestone consuming payments or delegation requests can end in conflict with the winning lineage; only continued sequencing gets it into the winning branch.
- **R1/R2:** without R1 the winner of a slot could first consume its own branch output, its capital, at tick 119, published on time, out of everyone else's reach; without R2 a branch could bring capital in at the slot boundary from its own previous branch or an older output. Shared coverage already makes such capital worthless in the score; R1 and R2 make it impossible.

### 4.7 Tokenomics: when does a sequencer break even?

| | Assumption | Value |
|---|---|---|
| B1 | machine cost | $200-500 a month |
| B2 | delegation cut kept by the sequencer | 3-5% of the chain inflation on delegated capital |
| B3 | fees | 5 transactions a second at 0.01 PROX, about 1.58M PROX a year in all |
| B4 | capital | 10% of the supply own, 80% delegated, 10% idle; N equal sequencers hold 0.9·S/N each |
| B5 | uptime | 95% |
| B6 | bonus | 1 PROX a slot on top of chain inflation, about 1/N of it to each sequencer |

**Operating income** is what running a sequencer adds over delegating its own capital elsewhere: the cut, the bonus and fees. **Break-even** is where it pays the machine at the token price; market cap = price × supply. Ranges from the best case ($200, 5% cut) to the worst ($500, 3%); income at a 4% cut, PROX a year per sequencer (cut / bonus / fees):

| N | Dec 2026, supply 103M | market cap | price | Dec 2027, supply 1,047M | market cap | price |
|---|---|---|---|---|---|---|
| 30 | 10,475 / 102,650 / 52,557 | $1.5-3.8M | $0.014-0.037 | 96,615 / 102,650 / 52,557 | $9.1-27.6M | $0.009-0.026 |
| 50 | 6,285 / 61,590 / 31,534 | $2.4-6.3M | $0.024-0.061 | 57,969 / 61,590 / 31,534 | $15.2-46.0M | $0.014-0.044 |
| 70 | 4,489 / 43,993 / 22,524 | $3.4-8.8M | $0.033-0.086 | 41,406 / 43,993 / 22,524 | $21.2-64.4M | $0.020-0.061 |
| 100 | 3,143 / 30,795 / 15,767 | $4.9-12.6M | $0.048-0.123 | 28,984 / 30,795 / 15,767 | $30.4-92.0M | $0.029-0.088 |

Early on the bonus carries the operation; by the end of mining the delegation cut, which grows with the supply, takes over. Fees are the least certain input.

## 5. Implementation

### 5.1 Ledger: no new EasyFL symbols

Function codes are finite and never freed (327 of 703 EasyFL-bodied codes free); replacing a body keeps the code. Every rule goes into an existing function of the same arity, in a new `ledger/def/upgrade9.easyfl`; one-use constants (τ, k, κ, the quantum, the lottery start) are written inline:

| Rule | Function whose body is replaced | Helpers |
|---|---|---|
| fixed bonus (3.2) | `_chosenBranchBonus`: the literal 1,000,000 motes. Name kept, with a comment. | — |
| bonus on top (3.2) | `_expectedInflationAmount`: for a branch's sequencer output, `chainInflationOneSlot` on the predecessor plus `_chosenBranchBonus`. `_validInflationAmount` already requires a branch to match exactly; the cumulative counters stay correct. | `chainInflationOneSlot`, `_predecessorInflatableAmount`, `slotOfInputByIndex` |
| no sealed bid | `_sealedBidRevealed`: always true. `constBranchSaltTxConstraintIndex` and `_branchSalt` stay, unused. | — |
| capital fields (3.3) | `_seqExtensionShape`: elements 1-3 by the table of 3.3, the weight w_t(P), the key-change row and the pre-X row | `_selfSeqExtension`, `_predSeqExtension`, `frozenCoverageAt`, `delegationEpochFromSlot`, `selfIndexValue`, `txHolderID`, `isBranchTransaction` |
| R1 (3.4) | `checkPreBranchConsolidationTicks`: the chain predecessor is not a branch | `_predIsBranch`, `_selfChainID`, `constBootstrapChainID` |
| R2 and the gate (3.1, 3.4) | `_branchInputs`: R2; from slot X+2 the gate of Annex A on the branch's own e2, the consumed parent stem's supply and total coverage, and the slots of the branch and of the parent stem; the bootstrap chain exempt | `_predIsBranch`, `_consumedIsStem`, `vrfProofToHash(vrfProofOnSuccessor)`, the parent stem's `stemLock` arguments, `slotOfInputByIndex`, `txSlot` |

σ stays `constBranchTieBreakSigma`.

### 5.2 Node and sequencer

- **Lottery term:** replaces σ·u − B in `attacher.scoreBonusAdjustment` and the exact tie-break of `core/vertex/cmp.go`, from slot X+2 (U alone in X and X+1); the bonus is taken out of the score whether consumed or not. The curve, the gate and T are computed exactly as Annex A specifies; its vectors are unit tests.
- **The cap (3.5):** the branch's capital is capped by the weight of its chain's output in the parent's state, read with one point lookup per branch, in the ranking and in the sequencer's own eligibility check.
- **D9:** every value read is carried by the branch itself (its e2, its stem's supply and slot inflation, its VRF proof), or is a point lookup in the parent's state; nothing is summed over the state.
- **Pruning across gaps:** `core/core_modules/branches/branches.go`, the txID pruning.
- **Uptime for the rating** (3.8): computed in the API over the last 360 slots of the latest reliable branch's lineage, a point lookup per branch and sequencer; served in `get_sequencers`.
- **Monitor** (3.8): `api/monitor`.
- **Sequencer `v3`,** every change switched on at slot X (no new sequencer version): the gate in the branch proposer and the bootstrap sequencer branching every slot; recovery after an empty slot; quiet mode by the waiting work; R1/R2 respected by the branch builder and the zone proposers; the synced test tolerating one empty slot.
- **Capital fields** are written on every sequencer output from the release on, unchecked before X.

### 5.3 Activation

One release lists the upgrade at slot X, to be set after the revision is built and rehearsed. From X: the bonus, the capital fields, R1, R2, pruning across gaps and the sequencer changes. From X+2: the gate and the lottery, so that every chain active since X has fields the ledger checked when the first gated branch reads them. In slots X and X+1 branches are not gated and ties are ordered by U alone. Wallet and rating changes ship in the same release and apply at once.

### 5.4 Tests and rehearsal

- **Ledger:** the gate at its boundary, against the vectors of Annex A, at participation 80%, 70%, 60% and between, after gaps of 1 to 4 slots, the bootstrap chain exempt and the first branch after genesis; the bonus exact (one mote more or less refused); D10; R1 and R2 including the bootstrap exemption; every row of the table of 3.3, including a key change, a predecessor from before X, a freeze running out between the predecessor and the reading transaction, and capital leaving within a slot; all before X, between X and X+2 and after; a genesis that folds the upgrade.
- **Node:** the curve, the gate and T against Annex A; the cap from the parent's state (a chain spending an output privately in several siblings); weight-0 branches; the bootstrap chain winning only slots no eligible branch reaches; the monitor's gap and empty-slot counts; shares and splitting as statistical tests; an empty slot recovered in the next slot; the uptime count; quiet sequencers (entry and vote only, eligible ones adding a final milestone and a branch; reverting on a request and on an entry left out; `sequencer.never_lazy` set to `true`); `produce_branches` without effect.
- **Rehearsal:** a local network with sequencers on separate keys and an attacking group (several chains, under half of the capital) hiding content, duplicating branches, changing keys at a window boundary and trying the variants R1 and R2 refuse; old and new builds across X and X+2; rolling restarts; forced empty slots (a test build with τ small), and runs of empty slots ended by the doubling with the bootstrap sequencer stopped; a participation falling from 85% to 60%. Measure how often eligible siblings tie exactly, the shared-coverage deficit of winners, the inclusion delay of fee-paying transactions, and the time to the next healthy branch under correlated outages.

## Parameters

| Parameter | Value | Where |
|---|---|---|
| gate constant τ | 0.14 (14/100) at participation of 80% or more | ledger, `_branchInputs` |
| participation bounds | 80% (τ starts to open), 60% (no gate) | ledger, `_branchInputs` |
| gap limit | the threshold doubles per empty slot; no gate after 4 | ledger, `_branchInputs` |
| bonus | 1 PROX = 1,000,000 motes, on top of chain inflation | ledger, `_chosenBranchBonus`, `_expectedInflationAmount` |
| pre-branch zone start | after tick 102 | ledger (upgrade 2) |
| range divisor k | 110 (C1 = S/110, C2 = S/55) | ledger, `_branchInputs`; node |
| curve strength κ | 1/2 | ledger, `_branchInputs`; node |
| capital quantum | 2^20 motes | ledger and node (Annex A) |
| σ | 10 PROX | ledger constant, `constBranchTieBreakSigma` |
| lottery start | X + 2 | ledger and node |
| design point | about 60 chains, 81% of the supply online | — |

## References

- S. Popov, *A Probabilistic Analysis of the Nxt Forging Algorithm*, Ledger 1 (2016) 69-83, doi [10.5195/ledger.2016.46](https://doi.org/10.5195/ledger.2016.46).
- RFC 9381, Verifiable Random Functions.
- `kb/dag_semantics.md` (D9, D10, §1.7), `kb/shared_coverage.md`, `kb/inflation.md`, `kb/sequencer_rating.md`, `kb/library_upgrade5.md`, `kb/library_upgrade7.md`, `kb/research/split_slots.md`.

## Annex A: the gate and the lottery in integer arithmetic

Every node must admit and rank branches identically, so everything is computed with unsigned integers, never with floating point. This annex fixes every step; any implementation that follows it gives the same bits. Amounts are in motes (1 PROX = 1,000,000 motes); ⌊ ⌋ is integer division, ≫ a right shift.

### A.1 Inputs

- U: bytes 0-7 of the VRF output of the branch's stem proof, big-endian.
- S: the parent's supply, the branch's stem `TotalSupply` less its `SlotInflation`.
- x: the branch's lottery capital, its own e2 (3.3); for the node's ranking, x' = min(x, w_t(Q)) (3.5).
- TC: the parent's total coverage, the `TotalCoverage` of the parent's stem; S equals that stem's `TotalSupply`.
- d: the branch's slot less the parent's slot, less one: the number of slots without a branch before it.

### A.2 The quantized curve

    Ĉ1 = ⌊S / 110⌋ ≫ 20
    x̂  = x ≫ 20
    ĝ  = ⌊(x̂·Ĉ1 + x̂·x̂) / (2·Ĉ1)⌋     x̂ ≤ Ĉ1
    ĝ  = x̂                            Ĉ1 < x̂ ≤ 2·Ĉ1
    ĝ  = ⌊(x̂ + 2·Ĉ1) / 2⌋              x̂ > 2·Ĉ1

The quantum of 2^20 motes is about 1 PROX. With the supply below 2^50 motes (1.1 billion PROX is about 2^50), x̂ and Ĉ1 are below 2^30 and every product fits in 64 bits. ĝ = 0 when Ĉ1 = 0.

### A.3 The gate

    Ŝ = S ≫ 20,  T̂C = TC ≫ 20
    no gate  ⇔  5·T̂C ≤ 6·Ŝ  or  d ≥ 4  or  the bootstrap chain
    θ₀ = min(⌊14 · ĝ · 2^24 / (100 · Ĉ1)⌋, 2^24)
    θ₁ = θ₀                                  5·T̂C ≥ 8·Ŝ           (p ≥ 0.8)
    θ₁ = ⌊θ₀ · 2·Ŝ / (5·T̂C − 6·Ŝ)⌋           6·Ŝ < 5·T̂C < 8·Ŝ     (0.6 < p < 0.8)
    θ  = θ₁ · 2^d
    eligible  ⇔  no gate  or  U ≫ 40 < θ

U ≫ 40 is the draw to 24 bits. 2·Ŝ / (5·T̂C − 6·Ŝ) is τ(p)/0.14. 14·ĝ·2^24 is below 2^58, θ₀·2·Ŝ below 2^56, θ below 2^28. Under the gate a branch of weight 0 is never eligible.

### A.4 The term T and its ties

    T = ⌊σ · ĝ · 2^64 / (ĝ · 2^64 + U · Ĉ1)⌋,     σ = 10,000,000;  T = 0 when ĝ = 0

The products need more than 128 bits; any exact integer arithmetic gives the same result. Between two branches a and b with equal T, a ranks first when U_a·ĝ_b < U_b·ĝ_a (128-bit products: the smaller U/ĝ); if the products are equal, the smaller U; if those are equal too, the smaller transaction ID. At the eligibility boundary T is close to ⌊σ/(1 + τ)⌋ = 8,771,929 for every weight; the quantization moves it by a few motes (8,771,941 for the small chain in the vectors).

### A.5 Test vectors

With S = 99,484,886 PROX, so ⌊S/110⌋ = 904,408,054,545 motes and Ĉ1 = 862,510:

| x (motes) | ĝ | θ | chance of eligibility θ / 2^24 |
|---|---|---|---|
| 0 | 0 | 0 | 0 |
| 10,000,000,000 | 4,820 | 13,125 | 0.000782 |
| 20,000,000,000 | 9,747 | 26,543 | 0.001582 |
| 452,204,027,272 | 323,441 | 880,803 | 0.0525 |
| 904,408,054,545 | 862,510 | 2,348,810 | 0.14 |
| 1,808,816,109,090 | 1,725,020 | 4,697,620 | 0.28 |
| 3,617,632,218,180 | 2,587,531 | 7,046,433 | 0.42 |
| 1,000,000,000,000,000 | 477,699,668 | 1,300,884,478 | always |

| x (motes) | U (hex) | eligible | T (motes) |
|---|---|---|---|
| 904,408,054,545 | 0x0000000000000000 | yes | 10,000,000 |
| 904,408,054,545 | 0x23D709FFFFFFFFFF | yes | 8,771,929 |
| 904,408,054,545 | 0x23D70A0000000000 | no | 8,771,929 |
| 904,408,054,545 | 0x5555555555555555 | no | 7,500,000 |
| 452,204,027,272 | 0x0A3D70A3D70A3D70 | yes | 9,036,143 |
| 20,000,000,000 | 0x0067AEFFFFFFFFFF | yes | 8,771,941 |
| 20,000,000,000 | 0x0067AF0000000000 | no | 8,771,941 |
| 20,000,000,000 | 0x0000100000000000 | yes | 9,999,156 |

**Participation and gaps,** for x = 904,408,054,545 motes (C1) and the same S, with TC = 2·p·S:

| p | d | θ | chance of eligibility |
|---|---|---|---|
| 0.90 | 0 | 2,348,810 | 0.14 |
| 0.80 | 0 | 2,348,810 | 0.14 |
| 0.75 | 0 | 3,131,746 | 0.187 |
| 0.70 | 0 | 4,697,620 | 0.28 |
| 0.65 | 0 | 9,395,240 | 0.56 |
| 0.62 | 0 | 23,488,095 | always |
| 0.60 | 0 | no gate | always |
| 0.80 | 1 | 4,697,620 | 0.28 |
| 0.80 | 2 | 9,395,240 | 0.56 |
| 0.80 | 3 | 18,790,480 | always |
| 0.80 | 4 | no gate | always |

The vectors were produced by an independent reference implementation in Python with exact integer arithmetic.

## Annex B: the efficiency curve

### B.1 One draw, used twice

Each branch has one draw U, the first 8 bytes of its VRF output, read as u = U / 2^64, uniform in [0, 1), and a weight g = g(x), its lottery capital x passed through the curve. Both rules compare the same ratio U/g:

1. **Eligibility (ledger):** a branch is valid only if u · C1 < τ · g, that is, U/g below a fixed threshold. A sequencer is eligible in a share τ·g/C1 of the slots, in proportion to g, capped at 1; at x = C1 and τ = 0.14, in 14% of them.
2. **The winner (node):** among the eligible siblings, the smallest U/g wins, the best draw relative to the weight.

g therefore counts twice: in how often a sequencer is admitted and in how well it ranks once admitted. Each sequencer wins close to g / Σg of the slots (within about 2%, 4.1).

**In the score,** the ranking becomes the term T = σ·g / (g + u·C1), between 0 and σ = 10 PROX, added to the branch's score. Siblings that took in the same public content tie exactly on shared coverage, and T decides among them; a branch ahead on shared coverage by more than σ wins anyway. The lottery decides between equals and does not override coverage.

### B.2 The weight grows everywhere; the efficiency has its maximum in the range

With C1 = S/110, about 0.91% of the supply, and C2 = 2·C1, about 1.82%:

| capital x | g(x) | efficiency g(x)/x | each further token counts |
|---|---|---|---|
| below C1 | x·(1 + x/C1)/2, growing slower than x | below 1, rising from 0.5 towards 1 | from 0.5 up to 1 |
| C1 to C2 | x | exactly 1, the flat maximum | 1 |
| above C2 | (x + C2)/2, still growing | below 1, falling towards 0.5 | 0.5 |

g itself never levels off: more capital always gives more weight, and a larger sequencer always has a better chance than a smaller one, so the curve caps no one. What has its maximum on [C1, C2] is the efficiency, the weight per token. Since wins are close to g/Σg, a sequencer's bonus income per token it holds is proportional to g/x.

At a supply of 100M PROX (C1 about 0.91M, C2 about 1.82M), against a sequencer in the range:

| capital | g/x | wins per PROX |
|---|---|---|
| 45,000 PROX (0.05·C1) | 0.53 | about half |
| 0.45M (0.5·C1) | 0.75 | three quarters |
| 0.91M to 1.82M | 1.00 | full |
| 3.6M (4·C1) | 0.75 | three quarters |
| 9.1M (10·C1) | 0.60 | 60% |

### B.3 Why this sets the size of sequencers

- **Below the range** (under about 1% of the supply) every token weighs less than one. Two sequencers of 0.5·C1 have g = 0.375·C1 each, 0.75·C1 together; merged into one of C1 they have g = C1, a third more wins. Merging, or attracting delegations, pays until C1.
- **Inside the range** g = x: splitting or merging changes nothing.
- **Above the range** (over about 2%) every token beyond C2 counts half. One sequencer of 4·C1 has g = 3·C1; split into two of 2·C1 it has 4·C1, a third more. Splitting, or shedding delegations, pays. Delegators move the same way: the rating's range fit ranks a target by what one more PROX adds to its g, and placement avoids taking a target above C2 (3.8).

The efficient size is thus 1% to 2% of the supply, between p·k/2 and p·k sequencers for a participating share p, about 50 to 100 at the participation expected (4.4).

### B.4 Neither endless splitting nor endless consolidation

The curve bounds useful chain size from both sides:

- **Splitting stops at C1.** Pieces kept within [C1, C2] lose nothing, since g = x there; pieces below C1 lose weight: a C1 chain split into two of 0.5·C1 goes from g = C1 to 2 × 0.375·C1 = 0.75·C1, a quarter less. Endless splitting drives the efficiency towards 0.5.
- **Consolidation stops at C2.** Merging up to C2 loses nothing; beyond it every further token counts half: two chains of 2·C1 merged into one of 4·C1 go from 4·C1 to 3·C1, a quarter less. Endless consolidation drives the efficiency towards 0.5 too.
- **The optimum is a band.** Any division of a holding X into pieces within [C1, C2] gives the full weight, and the width factor of 2 guarantees one for any X ≥ C1: ⌈X/C2⌉ pieces of X/⌈X/C2⌉ each. A chain costs something (a machine, 20,000 PROX of its own capital), so a holder above the band splits into the fewest pieces that fit. A holder below C1 has no efficient size alone and gains by pooling, in practice by delegating.
- **Inside the band the curve pushes neither way.** Two second-order effects pull in opposite directions and roughly cancel: the sit-out favours more pieces slightly (after a win only the winning piece sits out), Nxt's linear rule favours larger chains slightly (1-5%, growing with the share).
- **The band moves with the supply.** C1 is a fraction of the supply, which grows about tenfold during mining (about 103M PROX in December 2026, about 1,047M at the end of mining). A chain in the range today falls below C1 unless its capital grows with the supply: a steady pull to attract delegations or merge while mining lasts, and a stable band after it.

### B.5 When a chain costs nothing

The curve rewards the size of a chain, not of an owner. If running one more chain costs next to nothing (several nodes on one machine, the own-capital minimum small next to C1), a large holder splits into in-range chains and wins in proportion to its capital, as it would without the curve. A holder of 20% of the supply, about 22·C1, has g = 12·C1 as one chain and 22·C1 as 11 to 22 chains in the range.

- **Control by one owner is unchanged.** The same capital carries the same consensus weight and the same share of wins, spread over more chains. No rule can tell that several chains share an owner: in a permissionless ledger concentration of ownership is a Sybil question, which no curve settles. The top end of the curve limits concentration only as far as splitting costs something.
- **What the curve still does:** chain sizes even out in [C1, C2], so the number of chains is bounded by the participating capital, about 50 to 100, not by how cheap chains are; the branches a slot stay about τ·Σg/C1, since eligibility is in proportion to g and a split chain's pieces are admitted together about as often as the whole; small holders gain by pooling through delegation.
- **The one real cost is liveness.** Many chains on one machine or one provider fail together, and the empty-slot figures (4.2) assume independent sequencers. Correlated outages raise the empty-slot rate, which stays bounded by the doubling per empty slot (3.1) and by the bootstrap chain while it runs.
- **What can spread ownership lies outside consensus:** delegators choosing targets by cut and uptime (the rating, 3.8) and default wallets steering delegations into the range. Neither binds a determined large holder.

### B.6 Against a linear weight

The aim is a bounded number of sequencers and no high concentration. Compared with a linear weight g = x under the same gate and ranking:

**The number of sequencers.** With a linear weight splitting and merging are neutral, or, under Nxt's rule, merging is slightly favoured: nothing but the fixed cost of a chain moves its size, and the number of chains can be anything from a few large ones to thousands of small ones. With the curve, small chains (below C1) gain by pooling through delegation and large ones (above C2) by splitting, so the number settles in a band set by the supply, between about p·k/2 and p·k: about 47 to 105 at participation 0.85 to 0.95.

**Concentration in one chain.** The curve reverses the incentive (figures from 4.1 and B.4, the linear column from the size bias of Nxt's rule):

| | linear weight, Nxt's rule | the curve |
|---|---|---|
| the top sequencer at 15.6% of the capital (the network of 4.1) | wins about 16.4%: its size is rewarded | wins 13.6% |
| one chain of 4·C1 split into two of 2·C1 | about −1 to −2%: growing pays | +33%: splitting pays |
| one chain of C1 split into two of 0.5·C1 | about 0 | −25%: pooling pays |

With a linear weight the bias of Nxt's rule pushes towards fewer, larger chains; with the curve every chain above about 2% of the supply has a reason to shrink.

**Concentration in one owner.** Neither weight prevents it: an owner can run many chains, and nothing tells (B.5). With chains costing next to nothing it keeps its full share under both; the curve only makes it spread that share over chains in the range, which also spreads its weight in consensus over more nodes.

**Strength.** The curve acts through the bonus lottery alone, so its force is the bonus's share of a sequencer's income: dominant early, about half at the end of mining, smaller after (B.8). The direction holds throughout; the force fades as the delegation cut grows.

In short: against a linear weight the curve bounds the number of sequencers and the size of chains; the spread of ownership is left to delegators and wallets.

### B.7 Against a bonus depending on the number of sequencers (an open alternative)

An alternative proposal makes the bonus depend on the number of sequencers, counted in the branch's past cone as an oracle value the nodes check (`numSeq` of the stem's oracle data already carries the count of distinct sequencers; the ledger cannot count a past cone in EasyFL, so the nodes recompute and check it, as they do the coverage delta). It can be combined with the curve. It answers another question than the lottery:

| | the capital-weighted lottery with the curve | a bonus depending on the count of sequencers in the past cone |
|---|---|---|
| decides | who wins the bonus | how much the winning branch pays |
| rewards | capital, best at 1-2% of the supply a chain | consolidating many sequencers into the branch |
| splitting a chain | adds no weight (Sybil-resistant) | adds one to the count (Sybil-sensitive) |
| the number of sequencers | bounded by the efficient band, about 47 to 105 (B.6) | pushed up if the bonus grows with the count |
| D9 and enforcement | read from the branch's own outputs, checked by the ledger | read from the stem's oracle data, recomputed and checked by the nodes |

**The weak point of a pure count is Sybil.** The count is of chains, not owners: anyone can raise it by creating cheap chains (20,000 PROX of own capital and a node each) and folding them into its branch. A bonus growing with the count subsidises such chains, the opposite of a bounded number. The lottery resists this by construction, since splitting adds no weight.

**Two goals it could serve:**

- **(a) Rewarding broad consolidation.** Shared coverage makes leaving other sequencers out worthless; a bonus growing with the count would make taking them in profitable, the "paying for consolidation" the outside review raised. To resist Sybil, the count would include only chains with lottery capital of at least C1 (read from the capital fields of the chains in the past cone, at most the participating capital over C1 of them, about 105), or use a capital-weighted count, the effective number (Σx)²/Σx², with the same floor; and the bonus would saturate, for example the full bonus from half of the in-range chains on. Measure first, as the review suggests: whether issuers leave useful milestones out at all.
- **(b) Regulating the number of sequencers**, a bonus that falls as they multiply (a fixed total B shared as B/N, or a total depending on N). With one winner a slot, a flat bonus already gives each of N sequencers about B/N a slot, so making the total depend on N mostly changes the total issuance, not the incentive to join; and a count of chains can be inflated by splitting, in the direction the bonus favours. The curve already bounds the number of sequencers, from capital, which splitting cannot inflate.

**Status:** open. The preference of 2026-12-02 leans to (b); the analysis above finds the curve's bound more robust and (b) mainly a lever on issuance. To be settled before the activation slot is set; a count used in consensus would need the node-side check and its rehearsal.

### B.8 What softens it

- **Only the bonus lottery is affected.** Chain inflation and delegation income do not depend on the curve, so the incentive is as strong as the 1 PROX bonus a slot makes it: large while the supply is small, small after mining (4.3).
- **At the top,** Nxt's linear rule gives large sequencers slightly more than g/Σg (about 5% more at 15% of the weight, 4.1), and eligibility is capped at 1, reached at about 7·C1. Both are small next to the curve: splitting 4·C1 in two still gains about a third.


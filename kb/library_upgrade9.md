# Library upgrade 9: the branch lottery

> **BUILT on `feat/upgrade9`, listed at slot 447960 (Thursday 2026-12-10 08:44:09 UTC), the gate and the lottery from slot 448020.** Rehearsed locally 2026-12-04/05 (`.internal/upgrade9/rehearsal_log_2026-12-04.md`). Draft of 2026-11-30, revised 2026-12-01 and 2026-12-03 after three outside reviews and 2026-12-04 after the rehearsal (the reference sequencer's moves follow the order of the slot's branches) and for key rotation (the VRF key separated from the controller, 3.9) (the second: capital and keys weigh only once held through a full 60-slot period, so a run of wins cannot renew itself; the third: first use at X + 60, a branch without eligibility given T = 0, the bound over calendar slots, plain chains converted into sequencer chains, the sit-out removed): eligibility proportional to capital, one draw for admission and ranking, capital fields reset on a key change and weighed at the reading transaction's epoch, a cap from the parent's state, quiet sequencing driven by waiting work, a gate that opens as participation falls and with every empty slot. A library upgrade with node and sequencer changes switched on at the same slot. No new EasyFL symbol. Builds on shared coverage (`kb/shared_coverage.md`, release v1.8.2). Read before touching the branch bonus, branch validity, the score's tie-break term, the sequencer's branch and milestone policy, or the sequencer rating.

## Summary

Every slot, sequencers each produce a branch, and one of them becomes part of the agreed history; its sequencer receives the branch bonus. This upgrade changes who may branch, how the winner is chosen, and what it earns.

1. **Eligibility in proportion to capital.** A branch is valid only if its sequencer's VRF draw for the slot falls below a threshold proportional to the sequencer's capital passed through an **efficiency curve**. About 12 branches a slot are expected when 81% of the supply takes part, whatever the number of sequencers. The gate opens as participation falls below 80% and is gone at 60%; it doubles with every slot left without a branch and is gone after four, so the gate alone never leaves more than four slots in a row empty. The bootstrap chain may always branch, as the network's fallback.
2. **Fixed bonus on top of chain inflation.** The winning branch's sequencer output carries exactly its one slot of chain inflation plus 1 PROX. Bids are gone. Winning never costs the winner anything (invariant D10 of `kb/dag_semantics.md`).
3. **The Nxt principle.** Among the eligible branches equal on shared coverage, the reference sequencer prefers the one with the smallest draw relative to its weight wins: the same draw admits and ranks. Each sequencer wins close to its share of the curved capital (within about 2% in a dispersed network of in-range sequencers under the gate, up to about 5% more for one holding a large share), and splitting a holding does not pay inside the curve's range.
4. **Capital and keys are fixed long before the draw is known.** A branch weighs only with capital held continuously in its chain, and a VRF key held, through at least one full 60-slot period: the least the chain held since the start of the previous period. Capital moved in waits 60-120 slots; capital moved out stops counting at once. The fields are checked by the ledger, reset for a new chain or VRF key, and capped by the chain's capital in the parent branch's state.
5. **Capital enters early.** A sequencer's capital enters a slot through a milestone stamped by tick 102 (R1, R2), leaving the others time to take it in.
6. **Quiet sequencers.** A sequencer with nothing to process issues only two milestones in a slot, whatever its eligibility, so its pattern reveals nothing about its draws before the end of the slot.
7. **A VRF key of its own.** The key a chain draws with is recorded on its sequencer output, and is set only to the key that signs, only at the start of a period; the controller, which signs, may change at any transition, and the VRF key follows it at the next period. This removes the ledger's obstacle to rotating sequencer keys against a future quantum attacker; rotation itself is future work.

Finality, branch health and the choice of the final history are unchanged.

## 1. Background

- **Slot, tick:** a slot is 10.24 seconds, 128 ticks. A sequencer issues **milestones** during a slot and may issue a **branch** at the slot boundary; branches of one slot that continue the same branch of the previous slot (their **parent**) are **siblings**.
- **Coverage and health:** the capital of the parent's state a branch's past cone consumes. A branch is healthy above 7/12 of the supply; only healthy branches advance the latest reliable branch (LRB).
- **Score:** sequencers build on whatever gives their next milestone the biggest score, the adjusted coverage of `kb/dag_semantics.md` §1.7, plus a tie-break term. Under shared coverage a branch's own delta counts only the content that chains holding more than half of what the parent consolidated took in; siblings that took in the slot's public content tie, and the tie-break term decides.
- **Capital of a sequencer:** its own balance plus the coverage frozen with it by delegations. Chain inflation of capital A is A / (M0 + slot) a slot, M0 = `minimumInflatableAmount0` ≈ 30.3M: about 10% a year.
- **The seed of a slot** is the VRF output of the parent branch; a branch's own VRF proof is over the seed and the slot, under the key that signs the branch (from this upgrade, under the chain's VRF key, 3.9). The seed of slot s is public from the parent's publication, early in slot s−1.
- **Key changes** (library upgrade 5): a sequencer chain may move to another key only in a slot divisible by 60 (`constControllerChangeSlots`). This upgrade moves the restriction from the signing key to the VRF key (3.9).
- **The bonus rules in force today** (introduced by library upgrade 7; upgrade 8, the latest active, did not change them): sequencers bid a bonus of 1 mote to 5 PROX, sealed by commit and reveal; tied branches are ordered by σ·u − B; the bonus is paid instead of the winner's chain inflation.

## 2. Assumptions

Every guarantee below is argued against these, not against today's network:

- **The attacker** controls any share α of the capital, split over any number of chains, with any software and any number of keys; sees all public data at once and computes its own draws for any situation; publishes when it likes, to whom it likes, conflicting transactions included; may create content honest sequencers cannot take in; moves its own tokens between its chains freely (delegated coverage only as fast as delegations move).
- **The share it can hold.** The lottery is designed to withstand an attacker holding up to about a third of the online curved weight (m = A/H ≤ 0.5, 4.4): a run of wins renewing itself then starts less than once in a billion years. Above it the bound weakens, and at a majority of the curved weight the attacker wins by its weight anyway.
- **The ledger** gives one VRF value per key and input (RFC 9381), counts delegated coverage once (the frozen-coverage bound), and keeps every token in one chain at the end of a slot.
- **Honest sequencers** hold most of the capital and run the reference rules; participation stays above 7/12 of the supply. Where the design relies on shared coverage, the attacker holds less than half of what the parent consolidated (less than 7/24 of the supply suffices, given a parent that consolidated at least 7/12).

If an assumption about the attacker fails, the bonus is what is affected: who collects it and which of the slot's transactions survive among siblings, which share their history. Participation below 7/12 stops the LRB, with or without this upgrade.

## 3. The rules

### 3.1 Eligibility (ledger)

Let U be bytes 0-7, big-endian, of the VRF output of the branch's stem proof (`vrfProofToHash`), u = U / 2^64 its value in [0, 1), x the branch's lottery capital (3.3), g = g(x) its curved weight and C1 the lower end of the range (3.5). A branch is valid only if

    u · C1 < τ · g,        τ = 0.14

computed in integers exactly as Annex A specifies, with τ = 0.14 when participation is at least 80% and no gap precedes the branch (below). The same U ranks the eligible branches (3.5): the gate admits the branches whose U/g is below a threshold, and the smallest U/g wins.

- **Participation opens the gate.** p is the parent's participation, its stem's total coverage over twice its supply (`TotalCoverage` / (2·`TotalSupply`), a value the parent's stem carries; in steady state the total coverage is about twice a slot's coverage delta). For p ≥ 0.8, τ = 0.14; for 0.6 < p < 0.8, τ = 0.14 · 0.2 / (p − 0.6), so 0.28 at 70% and 0.56 at 65%; for p ≤ 0.6 there is no gate: every branch is eligible, as before this upgrade.
- **Gaps open the gate.** With d the number of slots without a branch between the parent and the branch (the branch's slot less the parent's, less one), the threshold is multiplied by 2^d; for d ≥ 4 there is no gate. The gate alone therefore never leaves more than four slots in a row empty, whatever the draws, the weights or the software, the bootstrap sequencer running or not; a branch still needs an online issuer with a valid milestone, and the latest reliable branch a healthy one.

- **Expected branches:** τ·G/C1 a slot, G the summed weight of the online chains, whatever the number of chains or how the capital is split, while τ·g ≤ C1 for each chain; in general Σ min(1, θ_i/2^24). A chain of about 12.3·C1 of capital or more (weight 7.14·C1) is always eligible.
- **The bootstrap chain is exempt.** It may branch in every slot and ranks by U/g like any other; when it is not eligible by the formula it ranks below every branch that is, so it wins only a slot no other eligible branch reaches. It keeps the network alive at genesis, where it is the only chain, and in any slot where nobody else is eligible; it gains nothing beyond those slots. The first branch after genesis, the bootstrap chain's, distributes the initial supply.
- **Weight 0 means no branch** while the gate applies, for every other chain: a new chain, a chain after a key change and a chain whose capital fields are not mature (3.3) cannot branch until they are.
- **No gate** (p ≤ 0.6, d ≥ 4) admits every branch, weight 0 included; the ranking (3.5) still orders them, weight 0 last.
- **Activation in two phases.** The capital fields are enforced from slot X, the first slot of a 60-slot window; the gate and the lottery apply from X + 60, when every chain active since X has a full period checked by the ledger (5.3).

### 3.2 The bonus (ledger, D10)

The sequencer output of a branch carries **exactly** one slot of chain inflation on its predecessor's inflatable amount **plus 1 PROX**. It may not waive the chain inflation (a non-branch transition still may mint 0). No other output of a branch carries the bonus. The sealed bid of upgrade 7 is removed. This is invariant D10 of `kb/dag_semantics.md`: winning never costs the winner. Until this upgrade the ledger paid the bonus instead of the chain inflation.

### 3.3 Capital fields (ledger)

**What they are for.** Eligibility and the lottery depend on how much capital a sequencer has. That value must be:

- **checked by the ledger**, so that a sequencer cannot claim more than it has;
- **fixed long before the draw is known**, together with the key that draws, so that nobody can bring capital or a key to a chain after foreseeing a seed (4.4): the value a branch weighs with is capital held continuously, under the same VRF key, since the start of the previous 60-slot period;
- **readable from the branch transaction itself**, without searching the ledger state (invariant D9).

For this, every sequencer output carries two small fields, which the sequencer writes and the ledger checks, and a branch records its lottery capital in a third.

**Periods.** The periods are the 60-slot windows of library upgrade 5 (`constControllerChangeSlots`): period π covers slots 60π to 60π + 59. A chain may change its VRF key only in the first slot of a period (3.9), so one constant governs both rules.

**The weight of an output.** w_t(o), the weight of a chain output o read by a transaction of slot t, is its balance plus its frozen coverage at the epoch offset of slot t: the cell of the output's frozen-coverage vector for the number of the chain's delegation epochs between the output's slot and t (`frozenCoverageAt`, 0 beyond the vector). A freeze that ran out before t, even while the chain was inactive, no longer counts.

**The fields.** They are elements 1 and 2 of the sequencer output's extension tuple (the tuple at `seqExtensionConstraintIndex`, 6):

- **M1 (8 bytes): the least the chain held since the start of the current period,** the minimum of the weights of its outputs in the period and of the output it entered the period from.
- **M0 (8 bytes): the same since the start of the previous period.** It spans 60 to 120 slots, so there is never a short window right after a period starts.

**How they are filled in.** Let P be the chain predecessor of a sequencer output o of slot t, m = min(w_t(P), w_t(o)) what the chain held just before and just after o, and b the number of period boundaries between P and o (the number of periods started after P's slot, up to and including o's slot).

| the new sequencer output o is | M0 | M1 |
|---|---|---|
| a chain origin | 0 | 0 |
| carrying another VRF key than its predecessor (a VRF key change, first slot of a period, 3.9) | 0 | m |
| the first after X, its predecessor from before X (P's fields read as zero, whatever they hold) | 0 | m |
| b = 0: in the same period as P | min(P.M0, m) | min(P.M1, m) |
| b = 1: in the period after P's | min(P.M1, m) | m |
| b ≥ 2: P held unchanged through at least one whole period | m | m |

A new chain may be created in any slot, so its M1 starts at 0: the period it starts in does not count, and it weighs from the start of the second period after its creation, 60 to 120 slots later. A plain chain cannot become a sequencer chain: since library upgrade 5 every sequencer output other than an origin must extend a sequencer output, so every sequencer chain starts at an origin, with zeros, and no plain chain's unchecked tuple or freely chosen key reaches the fields. A VRF key changes only at the start of a period, and X is the start of one, so those rows start M1 at m and weigh after exactly one period.

**The lottery capital** of a branch of slot s extending P (its chain predecessor, rule R2), with b the number of period boundaries between P and the branch:

- **b = 0: min(P.M0, w_s(P));**
- **b = 1: min(P.M1, w_s(P));**
- **b ≥ 2: w_s(P),** since P was held unchanged through the whole of the previous period;
- **0** when P was produced before X: its fields were never checked;
- **0** when the branch changes the VRF key (3.9): the new key's draw for the slot is known a slot ahead, so a key chosen for it must not weigh at once.

In each case it is the least the chain held, without interruption, since the start of the period before the branch's, and no more than it holds now. A branch records it as element 0 of its sequencer output's tuple (8 bytes; element 0, the bid commitment of upgrade 7, is unused since the bid is gone, and is empty on other outputs), so that eligibility and the lottery read it from the branch itself. M0 and M1 carry their running values through branches.

**Increases wait, decreases count at once.** Capital moved into a chain counts only once it has stayed through a whole period, 60 to 120 slots; capital moved out lowers the weight in the same slot, through w_s(P) and the minimum. Capital moved from chain A to chain B therefore stops counting in A at once and counts in B only after the maturing period: meanwhile it counts nowhere, and never twice. Nothing is flagged: an exit simply lowers the weight to what the chain holds.

**Example.** A chain holds 1.0M PROX through period A. During period B it receives 0.5M at slot 20 of the period and loses 0.3M at slot 40. Throughout B and C its weight stays 1.0M: the 0.5M is not counted, and 1.0M is still below the 1.2M held. In period C, 0.4M more leaves at slot 30: the weight drops to 0.8M at once. In period D the weight is 0.8M, the least held since the start of C.

**A large delegation.** A delegation frozen into a sequencer is an increase like any other: it reaches eligibility and the lottery only after the maturing period, 60 to 120 slots. Coverage (the ledger and branch coverage, health, the latest reliable branch), the delegator's advance and the sequencer's cut count it at once, as before this upgrade. A delegation that stays with its sequencer leaves the weight once per freeze term, for the safe revocation window and one maturing period: 120-180 slots, 0.3-0.5% of a 60-epoch term and 20-30% of a one-epoch term (whether a one-epoch freeze is possible is still to be checked). Any fix for unbroken renewals must keep the delegator's revocation window.

**Boundary cases.**

| case | when it first weighs |
|---|---|
| a new chain | from the start of the second period after its creation: 60-120 slots |
| a VRF key change | after one period: 60 slots |
| capital moved in | once held through a full period: 60-120 slots |
| capital moved out | at once, lower |
| a dormant chain returning | at once, with what it held throughout |
| chains active at X | from X + 60 |

**Size and layout.** The two fields add 16 bytes to each sequencer output, and the lottery capital 8 bytes to each branch.

**No sit-out.** The winner of slot s−1 competes in slot s like any other chain (why, 4.5).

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
- **All ranking is the reference sequencer's heuristic.** The ledger enforces only the gate. Which branch a sequencer extends is its own choice, and the nodes agree on validity, health and the latest reliable branch, none of which reads the ranking (invariant D11 of `kb/dag_semantics.md`: there is no fork choice rule). The rules below are the reference sequencer's, written so that seeking the biggest score is what pays.
- **A branch without E has T = 0.** E is one Boolean per branch: it passes the ordinary formula of 3.1 with its capped capital x' (below). A branch without E is the bootstrap chain's when it is not eligible by the formula, or one that passed the ledger's gate with x but not with x'. Its lottery term is 0, so at equal shared coverage an eligible sibling wins, and a fallback wins only by a lead in shared coverage: a lead above σ always, a smaller one unless T overturns it. Complete siblings tie on shared coverage, so in practice the bootstrap chain still wins only a slot no eligible branch reaches. One score gives one order, the same for every pair of branches.
- **The ranking:** the larger T first, which is the smaller U/g. Equal scores: a branch with E first, then the larger T; equal T: compare U_a·g_b with U_b·g_a in 128 bits (the smaller U/g first), then the smaller U, then the transaction ID. T lies between 0 (g = 0) and σ (U = 0); a branch at the eligibility boundary has T close to σ/(1+τ) = 8,771,929 motes whatever its weight (the quantization of Annex A moves it by a few motes), so eligible branches have T above about that value.
- **In the score,** T replaces upgrade 7's σ·u − B as the baseline branch's tie-break term. When two scores are equal, the lottery ranking above decides between branches, then the transaction ID.
- **The cap from the parent's state (node).** Siblings may carry conflicting histories, and an entry may re-attach its own chain's milestones of earlier slots that are not in the parent's state (a sequencer does so after a lost branch race, `kb/research/split_slots.md`). A chain could then spend a plain output privately in several chains and have each sibling count it. So every node caps a branch's lottery capital by the weight of the chain's output in the parent branch's state, a point lookup by chain ID (allowed by D9): x' = min(x, w_t(Q)), Q that output, 0 when there is none. A branch that passes the ledger's gate with x but not with x' has E false; the ranking uses x'. The sum of x' over all siblings is then bounded by the parent's state.
- **In slots X to X + 59,** before the gate applies, tied branches are ordered by U alone: what is at stake is those slots' bonuses, about 60 PROX.

### 3.6 Pruning across gaps (consensus)

A branch commit prunes the spent transaction records of every horizon slot from the previous branch's to its own (today: one slot, branch slot − 60), so a slot without a branch leaves nothing behind in the committed state.

### 3.7 Sequencer behaviour (reference sequencer `v3`)

- **Branching:** branch only when eligible (3.1, with the capped capital of 3.5) and above the minimum size. The bootstrap sequencer branches in every slot. `produce_branches` becomes a no-op (read, ignored with a warning).
- **After a slot with no branch:** an eligible sequencer branches from its own milestone of the parent's slot (R2 allows it).
- **The slot's preferred branch first.** Every milestone of a slot builds on the branch the slot prefers: the larger score and, among branches tied on score, the lottery's winner (3.5). Candidates on the same branch rank by score as before; a candidate on another branch is taken only when that branch ranks above by score. This holds for the first move, which chooses the branch, and for every move after it: a sequencer whose first move went elsewhere moves to the preferred branch (a re-anchor, eligible whatever its rank, since it extends an own output of the previous slot) and never leaves it for a heavier line. The first move waits for a pair on the preferred branch, at most six ticks past the post-branch consolidation tick, and while a branch of the slot it holds has no score yet, since an unscored branch ranks last: the slot's branches attach around that tick and a pair on one is ready later still. Ranking by score alone counts what each candidate brings in within the slot, so the two largest chains pair first, their line wins, and the lottery decides only among sequencers of equal capital: the reference sequencer would bring back the capital bias the lottery removes. In the rehearsal with 20, 15 and 11M PROX chains the lottery's best branch lost 13% of the slots with quiet sequencers and 23% without, and the smallest chain 31-38% of the slots it led; ordering the first move alone brought the first figure to 4-5% but left the smallest chain's share unchanged. With every move ordered, the same runs give 0 of 196 slots with quiet sequencers and 1 of 189 with full ones (that one won by a larger coverage delta), and the smallest chain wins 91% of the slots it leads.
- **Quiet sequencers.** In slot t a sequencer is **quiet** when it has no tag-along or delegation request waiting at its first move, whatever its eligibility. A quiet sequencer issues:
  1. **entry** at tick 9: extends its chain and endorses the branch;
  2. **vote**, once, in the pre-branch zone, unless its draw passes the gate for slot t+1 at full strength: extends its chain and endorses the heaviest milestones it holds;
  3. **if it is eligible for slot t+1:** a final milestone and its branch, at the end of the slot.

  Any sequencer whose draw passes the gate for slot t+1, the gate being at full strength, leaves out the zone milestone before its final one, quiet or not: that milestone would take in every chain, the final could then add no coverage, which the ledger requires, and the branch would go out without it. A sequencer that branches whatever its draw keeps it: the bootstrap chain when its draw does not pass the ordinary formula, and every sequencer while the gate is below full strength (participation under 80%, or an empty slot before), when most chains are drawn, few vote, and a final alone would reach too few chains for a healthy branch.

  A sequencer below the soft bound of upgrade 7 (less than 20,000 PROX of its own and less than 100,000 PROX of coverage, `QualifiesForBranch`) is kept out of the pre-branch zone, so its vote goes out by tick 102; the bound itself is unchanged.

  It turns into a full sequencer for the rest of the slot as soon as a tag-along or delegation request arrives, when its entry is on a branch the slot does not prefer (the first move went out before a preferred branch arrived), or when its entry is not in the past cone of the leading milestones by the time the zone opens. Since quietness depends on the waiting work and not on the draws, the pattern of a quiet sequencer shows nothing about its eligibility until the pre-branch zone, where a missing vote shows it about 15 ticks (1.2 seconds) before the final milestone does. A quiet sequencer publishes no flag or other declaration of being quiet: nothing would read it, its pattern shows it anyway, and a self-declared value invites trust it does not deserve. A config key `sequencer.never_lazy` (default `false`) set to `true` keeps the sequencer full in every slot.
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

### 3.9 The VRF key and the controller (ledger)

Library upgrade 5 fixes the key that signs a sequencer chain's transactions between periods (`_sequencerKeyFixed`): a sequencer output must be locked to the transaction's signer except in a slot divisible by 60. Its one reason is the branch VRF, verified under the signer's key over a message known a slot ahead: a chain free to move to any of many keys would pick the one with the best draw. The rule also forbids what a chain account otherwise allows. Its identity is the chain ID, not a key, so its controller could change at every transition: each public key would then be exposed once, in the signature spending the output locked to its hash, and only until that transition is final. That is a defence against a future quantum attacker, and this upgrade removes the ledger's obstacle to it.

From X the VRF key is fixed instead of the controller:

- **The VRF key** is element 3 of the sequencer output's extension tuple: the 32-byte public key under which the chain's branches prove their VRF. `stemLock` verifies a branch's proof under element 3 of the branch's sequencer output, no longer under the signer's key.
- **It is set only to the signer's public key,** and only on a chain origin, after a predecessor from before X, and in the first slot of a period; otherwise element 3 equals the predecessor's. The signature proves the chain holds the key. That proof is needed because the VRF message names no chain: a chain free to record another sequencer's public key could copy that sequencer's published branch proofs, byte for byte, and draw its numbers with its own capital. A change resets the capital fields (3.3): capital weighs only once held under one VRF key for a full period, as it weighed under one signing key before. A branch that itself changes the key records lottery capital 0, so the new key does not weigh in the slot it is chosen in either; upgrade 5 left that one slot open, the branch's lottery capital read from the predecessor.
- **The controller,** the holder of the output's `sigLock`, may change at any transition, and its change resets nothing. The chain keeps drawing under its VRF key, whose private key the old controller holds, until the next first slot of a period, where the new controller's own transaction moves the VRF key to its key (a reset). The reference sequencer tries no branch in between. The successor stays a `sigLock` and the predecessor a sequencer output (upgrade 5), so a chain cannot shed its VRF key by leaving the sequencer form.
- **Migration.** The successor of a predecessor from before X, whatever its tuple holds, carries the signer's public key as its VRF key: the release writes element 3 before X unchecked, so it is not read, as the capital fields of such a predecessor are not (3.3). The old rules fix the signer, so this opens no choice and needs no window slot: existing chains keep drawing under the key they draw under today, with no reset.
- **Chain origins** carry the key that signs the origin. A chain created for another controller draws under the creator's key until that controller sets its own in the first slot of a period, by when the chain would weigh nothing anyway: a new chain weighs only after 60 to 120 slots.

The grinding bound stays that of upgrade 5: one free choice of the drawing key per period.

**The VRF key is the signer's key at the moment it is set.** The reference sequencer signs and proves with its controller key and moves element 3 to it in the first slot of a period whenever they differ; neither the node's configuration nor `proxi` takes a separate VRF key. Rotating the controller is future work, and once this upgrade is active it needs no ledger change for milestones: a key derived per transition from a root key (the chain constraint carries the transition counter), and a secure sender for the tag-along commands to a sequencer whose key rotates (withdraw, askstop). It is designed separately and is not part of this upgrade. One constraint for it from this section: a chain whose first transaction of every period were signed by a fresh key would move its VRF key, and reset its capital, every period, so a rotating chain signs that one transaction with the key its VRF key already names.

**What the VRF key exposes.** It stays on the chain and is public. An attacker who breaks it cannot sign a branch, which takes the controller, and cannot grind, since an ECVRF output is unique per key and message. It learns the chain's future draws, which sharpens the seed suppression of 4.5 (a choice between two seeds) and nothing more. Once elliptic-curve keys can be broken, the lottery needs a post-quantum VRF; that is outside this upgrade.

The field costs about 33 bytes on every sequencer output, milestones included: the key must travel along the chain, and a hash of it would be no shorter.

## 4. Rationale and analysis

Figures marked *illustration* come from simulations; no rule depends on them.

### 4.1 The Nxt principle

The model is S. Popov, *A Probabilistic Analysis of the Nxt Forging Algorithm*, Ledger 1 (2016) 69-83, doi 10.5195/ledger.2016.46. Nxt's rule is that the smallest U/b wins, U uniform and b the participant's weight, and that only participants below a target take part. The paper's Exp-algorithm (the smallest |ln U|/b wins) gives each participant exactly its share of the weight, but needs a logarithm.

The upgrade uses Nxt's rule on curved weights g(x), with the target as the eligibility gate: the same U admits a branch (U/g below the threshold) and ranks it (the smallest U/g wins). It needs only multiplication, so the ledger checks it exactly with the symbols it has. The cost is that shares are not exact: a participant's share is close to, not exactly, g/G.

*Illustration* (τ = 0.14, 59 chains of 1.5·C1 and the owner's chains, 200,000 slots; ratio of the owner's share of wins to g/G): one chain of 2·C1 1.02; the same split into two of C1 0.99; four chains of C1 0.99; one chain of 4·C1 1.01; two of 2·C1 1.01. Deviations are within about 2% in such a dispersed network of in-range sequencers under the gate, and splitting is neutral or slightly penalised, where a gate independent of capital rewards it (4.4). Shares are not exact elsewhere: in a concentrated network the largest sequencer wins about 5% more than its curved weight (below), and without the gate (p ≤ 0.6 or d ≥ 4) Nxt's rule alone applies: of two tied chains with weights 2:1, the larger wins 3/4 of the time, not 2/3.

*Illustration,* a concentrated network: 20 sequencers holding 70% of the supply, each holding 0.85 times the next larger one, the largest 12·C1:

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

**Empty slots.** A slot has no eligible branch with probability Π(1 − τ·g_i/C1), at most e^(−τ·G/C1), over the online chains. Draws on fresh inputs are independent, but after an empty slot the threshold doubles, so the rates below are those of a first empty slot and a second in a row is far rarer. With τ = 0.14:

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

**After a gap the gate stays off one slot more.** A branch that follows empty slots carries its parent's coverage halved once per slot of distance, so its total coverage is low, and the next branch, built on it, reads a low participation: in the rehearsal p fell from about 0.75 to 0.48-0.57 after a gap, below 60%, so the slot after the recovering branch had no gate either. The gap opens the gate twice, by the doubling at the branch after it and by the participation one slot later. This is kept: it adds branches only next to a gap, where more chances of a healthy branch are welcome, and both effects end with the next slot that has a branch.

The doubling reads only the branch's slot and its parent's, so it needs no state and no new symbol. A group could try to force it by keeping its eligible chains silent, but a gap needs every eligible chain silent, honest ones included.

**Operations.** The monitor shows empty slots and the gap since the last branch; an alert fires on a gap of two slots. The first check is the bootstrap sequencer, the fallback of single empty slots; a gap reaching four slots repeatedly points at the gate itself, which only a library upgrade can correct, and which the doubling keeps from halting the network meanwhile.

**An empty slot costs one slot.** Slot s has no branch; no milestone can be issued in it (nothing in the slot to endorse, and bootstrap transactions start only when the LRB lags 3 slots). In slot s+1 each sequencer has a fresh draw on the same parent, and the eligible ones branch from their final milestones of slot s−1, carrying the delta the missing branch would have had. The cost is one slot of latency and one slot of chain inflation and bonus not minted, for everyone alike. Two empty slots in a row are rare (each doubles the chances of the next), and after four the gate is off; bootstrap transactions remain the fallback for an LRB lagging three slots, as today. They also end a split: after a slot left on several sibling branches, sequencers in quiet mode may each stay on their own, and then no branch covers enough to be healthy until bootstrap transactions consolidate, which drops the split slot. In the rehearsals a split cost 2 to 3 slots; the sequencer's convergence after a split slot is left to a later node release.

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

**Why credentials must mature: a run renews itself.** The seed of slot s is the VRF output of the winning branch of s−1. In slot t an attacker knows the seed of t+1, which of its own chains would win t+1 and that chain's output, the seed of t+2, and so which of its chains would win t+2 and the seed of t+3: it knows the seed of t+3 exactly in the event that it wins t+1 and t+2. If a key and capital chosen in slot t could weigh at t+3, the attacker could, every slot, try many fresh keys against that seed, create a chain with the best and move a tranche into it. If it then wins t+1 and t+2, the new chain wins t+3 almost surely, and each win reveals the next seed, so the run renews itself until its first loss. Under the outside review's model (81% of the supply online, three tranches of 0.37·C1 in rotation), an attacker with 10% of the supply trying 10⁵ keys a slot, about one core, would win 80% of slots instead of 11.4%. The bet is placed every slot, not once.

**The lag is the parameter.** A run can start only after the attacker wins k slots in a row unaided, k the number of seed-producing branches between fixing a credential and using it. Let A be the attacker's curved weight and H the honest one. Each of its credentials beats the best honest draw with probability at most a/H, so the expected number of winning continuations per step is m ≤ A/H, and by the first-moment bound a run of k starts with probability at most m^k, with no independence needed between paths. A slot with no branch does not change the seed, so it is not a step. Over L calendar slots the bound is (m + e)^L, with e a uniform bound on the chance that no timely honest credential qualifies: under the gate, with 77·C1 of timely honest weight (70% of the supply) and τ = 0.14, e ≤ exp(−0.14·77) ≈ 2·10⁻⁵; it is smaller once the gate opens, and 0 when one honest credential qualifies with certainty. Two assumptions are needed: m bounds a ratio of weights, and e needs a floor on the timely honest weight. With periods of 60 slots and capital held since the start of the previous period, L is at least 60, and e changes the table below only in its last digits. Expected run starts a year, over about 3·10⁸ starting points (every chain and slot of a year):

| m | k = 20 | k = 30 | k = 60 |
|---|---|---|---|
| 0.143 (10% of the supply, the review's example) | 4·10⁻⁹ | 10⁻¹⁷ | 10⁻⁴³ |
| 0.5 (a third of the curved weight, §2) | 290 | 0.3 | 3·10⁻¹⁰ |
| 0.7 | 2.4·10⁵ | 6.8·10³ | 0.15 |

60 is a margin, not a derivation: about 20 would do for the review's example, and 60 holds up to m ≈ 0.6. It costs a wait of 60 to 120 slots, 10 to 20 minutes, before new capital, a new chain or a new key weighs. A snapshot of the capital would not do: a chain could be emptied and refilled between two snapshots, and one tranche could count in several chains at their own snapshot times. Hence the minimum over every output of the chain since the start of the previous period. Moving the seed elsewhere would not help either: any seed is predictable conditional on the attacker winning the slots that produce it; only the lag between fixing a credential and using it sets the probability of a run's start.

**Key changes.** A chain may move to another VRF key only in the first slot of a period, and only to the key that signs (the rule of library upgrade 5, moved to the VRF key by 3.9), and the new key weighs after one full period. The same rule covers new chains, whose key is chosen when it is created, and the reset makes them weigh 60 to 120 slots later. The same hole exists in today's σ·u − B tie-break; only a ledger change closes it.

**The cap from the parent's state.** The ledger checks the fields over one chain's own history, which siblings need not share. If an entry may re-attach unpublished milestones of earlier slots, an output spent privately in k chains could be counted in k siblings. The parent's state holds exactly one output per chain, own balances are disjoint and a live freeze counts for one target, so with every branch's capital capped by its chain's output in that state the total over all siblings is at most the parent's total weight. Requiring every entry to start from the parent's state would give the same bound, but would forbid the recovery of left-out milestones after a lost branch race.

**Splitting and merging** (the curve's efficiency, Annex B). Since each chain wins close to its share of the curved weight, the change in total chance when capital A+B splits into A and B follows the sign of g(A) + g(B) − g(A+B):

| capital | 0.25·C1 | 0.5·C1 | C1 | 1.5·C1 | 2·C1 | 3·C1 | 4·C1 |
|---|---|---|---|---|---|---|---|
| gain from splitting in halves | −10% | −17% | −25% | −12.5% | 0 | +20% | +33% |

Below the range merging or attracting delegations pays, inside it nothing does, above it splitting or shedding delegations pays. The gate adds nothing to this: a split chain's pieces are admitted in proportion to their weight, as the whole would be (4.1). A width factor of 2 is the smallest with which any holding of C1 or more can be cut into in-range pieces.

**The range.** It is a fraction of the supply, so the number of sequencers does not depend on it: with every sequencer in [S/k, 2S/k] and a share p of the supply participating, there are between p·k/2 and p·k of them. k = 110 gives 47-105 sequencers at p = 0.85-0.95, likely the lower part (each sequencer costs a machine), the target being 50-100 throughout the mining period. The range is 0.90-1.81M PROX at 100M supply and 10-20M at 1.1 billion.

**Why this range, and when to widen it.** No single range is best; each consideration fixes one of its ends:

- **Decentralization fixes the top.** C2 = S/55, about 1.82% of the supply, is the largest share one chain holds at full efficiency, so a healthy branch (7/12) needs at least 32 chains of in-range size. A higher top concentrates; a lower one, 1.5% (S/66), would need about 39. The top stays where it is. The count of chains is not the count of owners (B.5): a higher upper count buys more chains, not proven independence.
- **Consolidation limits the count.** A milestone endorses at most 8 others, and the closing and final milestones of a slot give two levels, about 64 chains reached directly and more through quiet milestones and chains endorsing one another. Above about 100 chains, shared coverage needs more levels within a slot, and branches risk missing content and health. Nothing has been measured above 100.
- **The price limits what the count can be.** The flat bonus pays each sequencer about 3.08M/N PROX a year: 61,600 at N = 50, 30,800 at N = 100, 20,500 at N = 150, which needs about 1.5 times the N = 100 market cap of 4.7 to break even on the bonus alone. The curve bounds the count but cannot make more sequencers pay. If the price carries fewer than 50 sequencers, they sit above the range at somewhat lower efficiency and nothing breaks, so a wider range costs nothing while the price is low; it matters only when more want to join than the range admits.
- **The curve's force fades.** It acts through the bonus only, which falls from about 30% of the chain-inflation cap, what the whole supply earns in a slot, in December 2026 to about 3% after mining (4.3). The range shapes the network most in the first year, when the price carries the fewest sequencers.

So the upgrade launches with 50-100 (k = 110, C2 = 2·C1), which fits what one slot can consolidate and what the price can carry in the first year. Widening the lower end is a later step: 50-150 with C1 = S/165, C2 = 3·C1 = S/55 (the top unchanged) and τ ≈ 0.093 (0.14 · 110/165; this keeps the gate unchanged only for chains whose weight is unchanged, while chains between S/165 and S/110 gain weight, so traffic and empty-slot rates must be recomputed on the actual distribution), once a rehearsal shows healthy branches with 120-150 sequencers and the market cap carries more than 100 of them. The constants are inline in one EasyFL body, so the change is a body replacement with no new symbols, though Annex A's vectors and the tables of Annex B change with it. Widening lowers the gain from splitting below 3·C1 (4·C1 split in two gains 14% instead of 33%), while the push to split still begins at the same 1.82% of the supply. A step in between, width 2.5 (C1 = S/137, τ ≈ 0.11), gives about 50-125 at 90% participation.

### 4.5 What the lottery guarantees

- Shares close to g(x)/Σg among the branches compared as equal: within about 2% in a dispersed network of in-range sequencers under the gate, up to about 5% more for a large share, Nxt's rule alone without the gate (4.1).
- **Seed suppression.** A sequencer whose branch would win slot s−1 can withhold it, so that the runner-up's VRF output becomes the seed of slot s: a choice between two seeds, not an arbitrary one. If the runner-up is another operator's, the withholder gives up a certain 1 PROX and can recover at most one bonus in slot s, so a sequencer with one chain never gains. If the runner-up is its own chain, it keeps the bonus and chooses between two seeds for free, but the bound on runs (4.4) already counts every winning continuation of the attacker, its runners-up included. There is therefore no sit-out: making the previous winner wait one slot would not bind an operator withholding to its own runner-up, the bound on runs does not use it, and it would cost a field, a small incentive to split and some liveness after a large chain wins. Goals other than the bonus are not bounded by this argument.
- **No run of wins renews itself** while the attacker holds less than about a third of the online curved weight: a run needs 60 unaided wins in a row to start (4.4). Moving capital between own chains to follow the draws counts nowhere for a full period.
- Duplicate branches of one chain, and chains sharing a VRF key, give no extra draw: one VRF key, one parent and one slot give one U.
- **The band:** T is at most σ = 10 PROX, so it can overturn a shared-coverage lead below σ, not exactly in proportion to g. Exactness holds for exact ties of shared coverage, which complete siblings have.

### 4.6 Why quiet sequencing, the vote and R1/R2

- **Quiet, by the waiting work:** most sequencers have nothing to process in most slots, and a full sequencer's stream of milestones costs every node attachment and gossip. A trigger depending on eligibility would publish, a slot or two ahead, which chains cannot branch, and so which few can: the targets of a denial of service. Driven by the waiting work, the quiet pattern says nothing about the draws until the pre-branch zone, too late in the slot to act on.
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

Function codes are finite and never freed (327 of 703 EasyFL-bodied codes free); replacing a body keeps the code. Every rule goes into an existing function of the same arity, in a new `ledger/def/upgrade9.easyfl`; one-use constants (τ, k, κ, the quantum, the lottery start) are written inline, and the period is `constControllerChangeSlots`:

| Rule | Function whose body is replaced | Helpers |
|---|---|---|
| fixed bonus (3.2) | `_chosenBranchBonus`: the literal 1,000,000 motes. Name kept, with a comment. | — |
| bonus on top (3.2) | `_expectedInflationAmount`: for a branch's sequencer output, `chainInflationOneSlot` on the predecessor plus `_chosenBranchBonus`. `_validInflationAmount` already requires a branch to match exactly; the cumulative counters stay correct. | `chainInflationOneSlot`, `_predecessorInflatableAmount`, `slotOfInputByIndex` |
| no sealed bid | `_sealedBidRevealed`: always true. `constBranchSaltTxConstraintIndex` and `_branchSalt` stay, unused. | — |
| capital fields (3.3) and the VRF key (3.9) | `_seqExtensionShape`: element 3, the VRF key, kept, or set to the signer's public key on an origin, after a predecessor from before X and in the first slot of a period; elements 1-3 by the table of 3.3 (M0 and M1, running minima by period, counted by period boundaries; the reused symbols `_branchSalt`, now w_t(P), and `constBranchSaltTxConstraintIndex`, now "the predecessor carries checked fields" with the slot test first, so no output from before X is parsed, stale names kept; no frozen cell read past `constDelegationMaxFrozenEpochs`, as Go reads it), the weights w_t(P) and w_t(o), the reset rows, now keyed on a VRF key change; element 0 of a branch, its lottery capital | `_selfSeqExtension`, `_predSeqExtension`, `frozenCoverageAt`, `constDelegationMaxFrozenEpochs`, `delegationEpochFromSlot`, `signaturePublicKey`, `_isControllerChangeSlot`, `isBranchTransaction` |
| controller free (3.9) | `_sequencerKeyFixed`: the clause requiring the output's holder to be the signer outside a window slot is dropped; the predecessor a sequencer output and the `sigLock` kept. Name kept, with a comment. | `_consumedIsSequencerOutput` |
| VRF under the VRF key (3.9) | `stemLock`: the branch's VRF proof verified under element 3 of its sequencer output instead of `signaturePublicKey(txSignatureData)` | `vrfVerify`, `branchVRFMessage` |
| R1 (3.4) | `checkPreBranchConsolidationTicks`: the chain predecessor is not a branch | `_predIsBranch`, `_selfChainID`, `constBootstrapChainID` |
| R2 and the gate (3.1, 3.4) | `_branchInputs`: R2; from slot X + 60 the gate of Annex A on the branch's recorded lottery capital, the consumed parent stem's supply and total coverage, and the slots of the branch and of the parent stem; the bootstrap chain exempt | `_predIsBranch`, `_consumedIsStem`, `vrfProofToHash(vrfProofOnSuccessor)`, the parent stem's `stemLock` arguments, `slotOfInputByIndex`, `txSlot` |
| return receipt | `returnToSender`: as before, and the receipt paid to the master has exactly four elements (amounts, index values, `sigLock`, the input-index literal), the layout `NewReturnReceiptOutput` builds | `receiptNumConstraints` |

σ stays `constBranchTieBreakSigma`.

### 5.2 Node and sequencer

- **Lottery term:** replaces σ·u − B in `attacher.scoreBonusAdjustment` and the exact tie-break of `core/vertex/cmp.go`, from slot X + 60 (U alone in X to X + 59); the bonus is taken out of the score whether consumed or not. The curve, the gate and T are computed exactly as Annex A specifies; its vectors are unit tests.
- **The cap and E (3.5):** the branch's capital is capped by the weight of its chain's output in the parent's state, read with one point lookup per branch; a branch without E, eligibility with the capped capital, has T = 0. Both belong to the reference sequencer's ranking and its own eligibility check, not to validity (D11).
- **D9:** every value read is carried by the branch itself (its lottery capital in element 0, its stem's supply and slot inflation, its VRF proof), or is a point lookup in the parent's state; nothing is summed over the state.
- **Pruning across gaps:** `core/core_modules/branches/branches.go`, the txID pruning.
- **Uptime for the rating** (3.8): computed in the API over the last 360 slots of the latest reliable branch's lineage, a point lookup per branch and sequencer; served in `get_sequencers`.
- **Monitor** (3.8): `api/monitor`.
- **Sequencer `v3`,** every change switched on at slot X (no new sequencer version): the gate in the branch proposer and the bootstrap sequencer branching every slot; recovery after an empty slot; quiet mode by the waiting work; every move by the order of the slot's branches (3.7); R1/R2 respected by the branch builder and the zone proposers; the synced test tolerating one empty slot.
- **Capital fields** are written on every sequencer output from the release on, unchecked before X.
- **The input gate** (`core/core_modules/txinput_queue`): a sequencer transaction whose signer controls its chain, the chain predecessor it consumes being an output of the chain it claims and locked by a `sigLock` to the signer, found in the LRB state or in the memDAG on a vertex validated GOOD or on a milestone the node admitted as the same chain's own (a vertex enters the memDAG before it is validated), counts as from a known sender and is paced by its chain, not by the signer; any other is judged by its signer as before, since the chain ID a transaction carries is only a claim until the signature is checked against the chain. A sequencer is its chain: a controller change, allowed at any transition from X, neither resets its pace nor makes its node drop the first milestones of the new controller, which no output in the LRB names yet (in force at once, not switched at X).
- **The VRF key** (3.9): the reference sequencer signs and proves with its controller key, moves the chain's VRF key to it in the first slot of a period where they differ, and tries no branch while they differ; `proxi node seq init` writes the key that signs the origin. The transaction builder's optional proof key is a test hook: the key it writes is never taken from it.

### 5.3 Activation

One release lists the upgrade at slot X = 447960 (Thursday 2026-12-10 08:44:09 UTC). From X: the bonus, the capital fields, R1, R2, pruning across gaps and the sequencer changes. X is the first slot of a 60-slot window. From X + 60: the gate and the lottery, so that every chain active since X has a full period of fields the ledger checked when the first gated branch reads them. In slots X to X + 59 branches are not gated and ties are ordered by U alone. Wallet and rating changes ship in the same release and apply at once.

### 5.4 Tests and rehearsal

- **Ledger:** the gate at its boundary, against the vectors of Annex A, at participation 80%, 70%, 60% and between, after gaps of 1 to 4 slots, the bootstrap chain exempt and the first branch after genesis; the bonus exact (one mote more or less refused); D10; R1 and R2 including the bootstrap exemption; every row of the table of 3.3, including a new chain maturing after 60-120 slots, a key change maturing after one period, capital moved in counting only after a full period, capital moved between two chains counting in neither meanwhile, a dormant chain returning, a predecessor from before X (and a branch on it after a gap across X + 60), a freeze running out between the predecessor and the reading transaction, and capital leaving within a slot; branches at X + 59, X + 60 and X + 61; a fall and recovery within a period; a chain dormant across several periods; a plain chain refused as a sequencer predecessor (upgrade 5); a VRF key change refused outside the first slot of a period and accepted in it, with the capital fields reset; a controller change accepted in any slot, with no reset; the migration from a predecessor from before X, including one carrying an element 3; a branch whose controller differs from its VRF key verifying under element 3, and a proof under the signer's key refused when that key is not element 3; all before X, between X and X + 60 and after; a genesis that folds the upgrade.
- **Node:** the curve, the gate and T against Annex A; the cap from the parent's state (a chain spending an output privately in several siblings); weight-0 branches; the bootstrap chain winning only slots no eligible branch reaches; the monitor's gap and empty-slot counts; shares and splitting as statistical tests; an empty slot recovered in the next slot; the uptime count; quiet sequencers (entry and vote only, eligible ones adding a final milestone and a branch; reverting on a request, on an entry on a branch the slot does not prefer and on an entry left out; `sequencer.never_lazy` set to `true`); the first move and the later moves on the preferred branch however large a candidate on another branch, and a move back to it from another branch; `produce_branches` without effect.
- **Rehearsal:** a local network with sequencers on separate keys and an attacking group (several chains, under half of the capital) hiding content, duplicating branches, changing VRF keys at a window boundary, a sequencer moving to a new controller in an ordinary slot and trying the variants R1 and R2 refuse; old and new builds across X and X + 60; an attacker grinding fresh keys against foreseen seeds, without effect; rolling restarts; forced empty slots (a test build with τ small), and runs of empty slots ended by the doubling with the bootstrap sequencer stopped; a participation falling from 85% to 60%. Measure how often eligible siblings tie exactly, how often the lottery's best-ranked branch loses and each chain's share of wins against its share of best ranks, the shared-coverage deficit of winners, the inclusion delay of fee-paying transactions, and the time to the next healthy branch under correlated outages.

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
| maturing period | 60 slots, the windows of upgrade 5 (`constControllerChangeSlots`) | ledger |
| lottery start | X + 60, X the first slot of a window | ledger and node |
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
- x: the branch's lottery capital, recorded in element 0 of its sequencer output's tuple (3.3); for the node's ranking, x' = min(x, w_t(Q)) (3.5).
- TC: the parent's total coverage, the `TotalCoverage` of the parent's stem; S equals that stem's `TotalSupply`.
- d: the branch's slot less the parent's slot, less one: the number of slots without a branch before it.

### A.2 The quantized curve

    Ĉ1 = ⌊S / 110⌋ ≫ 20
    x̂  = x ≫ 20
    ĝ  = ⌊(x̂·Ĉ1 + x̂·x̂) / (2·Ĉ1)⌋     x̂ ≤ Ĉ1
    ĝ  = x̂                            Ĉ1 < x̂ ≤ 2·Ĉ1
    ĝ  = ⌊(x̂ + 2·Ĉ1) / 2⌋              x̂ > 2·Ĉ1

The quantum of 2^20 motes is about 1 PROX. With the supply below 2^56 motes (about 72 billion PROX; 1.1 billion PROX is about 2^50), x̂ and Ĉ1 are below 2^36, and everything in A.2-A.4 fits in 64 bits (θ and 14·ĝ·2^24) and in 128 bits (T). ĝ = 0 when Ĉ1 = 0.

### A.3 The gate

    Ŝ = S ≫ 20,  T̂C = TC ≫ 20
    no gate  ⇔  5·T̂C ≤ 6·Ŝ  or  d ≥ 4  or  the bootstrap chain
    θ₀ = min(⌊14 · ĝ · 2^24 / (100 · Ĉ1)⌋, 2^24)
    θ₁ = θ₀                                  5·T̂C ≥ 8·Ŝ           (p ≥ 0.8)
    θ₁ = ⌊θ₀ · 2·Ŝ / (5·T̂C − 6·Ŝ)⌋           6·Ŝ < 5·T̂C < 8·Ŝ     (0.6 < p < 0.8)
    θ  = θ₁ · 2^d
    eligible  ⇔  no gate  or  U ≫ 40 < θ

U ≫ 40 is the draw to 24 bits. 14·ĝ·2^24 is below 2^64 (below 2^58 while the supply is below 2^50 motes); θ₀ is at most 2^24, and with the factor 2·Ŝ / (5·T̂C − 6·Ŝ), whose denominator can be as small as 1 for some supplies, and the doubling, θ stays below 2^64. Under the gate a branch of weight 0 is never eligible.

### A.4 The term T and its ties

    T = ⌊σ · ĝ · 2^64 / (ĝ · 2^64 + U · Ĉ1)⌋,     σ = 10,000,000;  T = 0 when ĝ = 0

The products fit in 128 bits: the numerator σ·ĝ·2^64 is below 2^118, the denominator below 2^95. Between two branches a and b with equal T, a ranks first when U_a·ĝ_b < U_b·ĝ_a (128-bit products: the smaller U/ĝ); if the products are equal, the smaller U; if those are equal too, the smaller transaction ID. At the eligibility boundary T is close to ⌊σ/(1 + τ)⌋ = 8,771,929 for every weight; the quantization moves it by a few motes (8,771,941 for the small chain in the vectors).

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
| 1,000,000,000,000,000 | 477,699,668 | 16,777,216 | always |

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

g therefore counts twice: in how often a sequencer is admitted and in how well it ranks once admitted. Each sequencer wins close to g / Σg of the slots (within about 2% in a dispersed network of in-range sequencers under the gate, up to about 5% more for a large share, 4.1).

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
- **Inside the band the curve pushes neither way.** One second-order effect remains: Nxt's linear rule favours larger chains slightly (1-5%, growing with the share).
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

**Strength.** The curve acts through the bonus lottery alone, so its force is the bonus's share of a sequencer's income: dominant early, about 40% at the end of mining, smaller after (B.8). The direction holds throughout; the force fades as the delegation cut grows.

In short: against a linear weight the curve bounds the number of sequencers and the size of chains; the spread of ownership is left to delegators and wallets.

### B.7 An alternative proposal considered: a bonus depending on the number of sequencers

**The proposal.**

> The proposal is to make the branch bonus larger when few sequencer chains participate and smaller when many participate. The count is derived from the dependencies of each transaction. The lottery still decides who wins. The count determines how much the winner receives.

**The count.** `numSeq` in the branch stem's DAG delta data (formerly called oracle data) is the number of distinct sequencers active in the branch's slot. Every node recomputes it from the branch's past cone and treats the branch as bad on a mismatch; the ledger itself does not check it. The bonus would be

    bonus = K / numSeq,    for example K = 50 PROX

With N sequencers taking part, each slot pays K/N, so each sequencer expects about K/N² a slot. At K = 50 the bonus equals the flat 1 PROX at N = 50.

**Pros:**

- **A lever on the number of sequencers.** Bonus income per sequencer falls as 1/N² instead of 1/N. If the bonus alone has to pay a machine cost C, the flat bonus settles at N = 3.08M/C sequencers and this one at N = √(K · 3.08M / C). So N follows the square root of the token price rather than the price itself: it pays more when few take part and less when many do.
- **It equals the flat bonus at N = K,** so the tokenomics of 4.7 are unchanged at that point.
- **The count already exists** and the nodes already check it.

**Cons and consequences:**

1. **The incentive runs backwards.** The winner's bonus is K divided by the count of its own branch, so every sequencer it takes in lowers its pay.
   - Shared coverage makes private content worthless, but it does not make leaving content out costly. Sequencers whose milestones are not in the majority's shared content can be dropped at no cost to the score.
   - The winner is therefore paid to drop marginal sequencers (late, small, in the minority), and with them the tag-alongs and payments in their milestones.
   - It is also paid to publish, among its possible branch bodies, the one with the fewest sequencers. The draw does not depend on the content (one per key, parent and slot), so that choice is free.
   - "Larger when few participate" becomes "larger when few are included". The proposal punishes consolidation instead of rewarding it.
2. **Issuance is large when few take part.** About 3.08M slots a year, with K = 50:

   | N | bonus a slot | mint a year | each sequencer a year |
   |---|---|---|---|
   | 1 | 50 PROX | 154M | 154M |
   | 5 | 10 PROX | 30.8M | 6.2M |
   | 10 | 5 PROX | 15.4M | 1.54M |
   | 30 | 1.67 PROX | 5.1M | 171k |
   | 50 | 1 PROX | 3.08M | 61.6k |
   | 100 | 0.5 PROX | 1.54M | 15.4k |

   In December 2026 the whole supply earns about 3.35 PROX a slot of chain inflation (4.3). At N = 5 the bonus is three times that. At N = 1 it mints more than the supply in a year: a fresh network, a lineage left alone after a split or an outage, or an attacker's thin lineage. It is capped only by K a slot, 154M PROX a year at N = 1: large, not unbounded, and any form of the proposal needs a tighter cap.
3. **The number of sequencers.** Around N ≈ K it acts as a stabiliser. Below that it pays more: 171k PROX a year per sequencer at N = 30, against 103k with the flat bonus. Above it, it pays less: 15.4k at N = 100, against 30.8k. For the bonus part, the break-even prices of 4.7 rise about 1.4 times at N = 70 and double at N = 100. With K = 50, joining is deterred above 50 sequencers, the low end of the 50-100 target.
4. **Sybil.** The count is of chains, not owners, and nothing tells them apart.
   - Cheap chains (20,000 PROX and a node each, weight near 0, never winning) lower everyone's bonus if they get into branches: a lever for griefing. Honest winners would then leave them out, which is point 1's exclusion again.
   - Splitting above C2 now costs every winner a little, through the 1/N. The curve's +33% from splitting a 4·C1 chain dominates, so this is minor, but it pulls against the curve.
5. **D10.** Under D10 the ledger checks the bonus by itself. With K/numSeq the mint depends on a value only the nodes validate. Implementations that disagree on the count would disagree on whether a mint is valid, and a lax check would mint for free.
6. **The lottery.** It still decides who wins, and the amount changes nobody's chance. But 4.5's bounds on withholding and seed suppression price a win at a fixed 1 PROX. A prize that varies with the content, and is large when N is small, strengthens withholding, seed suppression and the look-ahead attack in a thin network.
7. **A consensus check outside EasyFL,** with its own rehearsal.

**A repaired form.** The only defensible variant, also not adopted, and worth considering only as an explicit subsidy for sustained low participation, with an issuance budget:

- read N from the **parent** branch's stem, not the winner's own: the winner cannot change it, and D9 holds;
- clamp it, K / clamp(N, K/2, 2K): a bonus between 0.5 and 2 PROX at K = 50, so issuance is bounded;
- count only chains with mature lottery capital above a floor, for example C1/2, against cheap chains;
- the check stays node-only, which is still a cost against D10.

**Why it is not advised.**

- **As proposed,** the winner earns more by consolidating less, and issuance reaches K a slot when few take part.
- **The repaired form** changes issuance rather than incentives, and keeps a node-only input in the mint, against D10. It is worth its cost only if the number of sequencers should depend less on the token price.
- **The curve already bounds the number of sequencers,** from capital, which splitting cannot inflate (B.4, B.6).

### B.8 What softens it

- **Only the bonus lottery is affected.** Chain inflation and delegation income do not depend on the curve, so the incentive is as strong as the 1 PROX bonus a slot makes it: large while the supply is small, small after mining (4.3).
- **At the top,** Nxt's linear rule gives large sequencers slightly more than g/Σg (about 5% more at 15% of the weight, 4.1), and eligibility is capped at 1, reached at about 12.3·C1 of capital (weight 7.14·C1). Both are small next to the curve: splitting 4·C1 in two still gains about a third.


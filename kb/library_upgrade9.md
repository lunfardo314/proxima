# Library upgrade 9: the branch lottery

> **SPEC, not built.** Draft of 2026-11-30, open for feedback; the activation slot is set after it. A library upgrade with node and sequencer changes switched on at the same slot. Changes: a random eligibility gate for branches; a fixed branch bonus of 1 PROX, always paid on top of the winner's chain inflation; a capital-weighted lottery (the Nxt principle) among the eligible branches; two ledger rules that make a sequencer's capital enter a slot early. No new EasyFL symbol. Builds on shared coverage (`kb/shared_coverage.md`, release v1.8.2). Read before touching the branch bonus, branch validity, the score's tie-break term, the sequencer's branch and milestone policy, or the sequencer rating.

## Summary

Every slot, sequencers each produce a branch, and one of them becomes part of the agreed history; its sequencer receives the branch bonus. This upgrade changes who may branch, how the winner is chosen, and what it earns.

1. **Eligibility gate.** A branch is valid only if its sequencer's VRF draw for the slot falls below C = 1/3. About a third of the sequencers branch in a slot instead of all of them, which removes most orphan branches.
2. **Fixed bonus on top of chain inflation.** The winning branch's sequencer output carries exactly its one slot of chain inflation plus 1 PROX. Bids are gone. Winning never costs the winner anything (invariant D10 of `kb/dag_semantics.md`).
3. **The Nxt principle.** Among the eligible branches equal on shared coverage, each sequencer wins with a chance exactly proportional to its capital passed through an **efficiency curve**, which rewards sequencers of 0.9 to 1.8 percent of the supply and discounts smaller and larger ones.
4. **Capital enters early.** A sequencer's capital must enter a slot through a milestone stamped by tick 102, so the others always have time to take it in.
5. **Lazy sequencers.** A sequencer that cannot branch in the next two slots and has nothing to process issues only two milestones in the slot.

Finality, branch health and the choice of the final history are unchanged.

## 1. Background

- **Slot, tick:** a slot is 10.24 seconds, 128 ticks. A sequencer issues **milestones** during a slot and may issue a **branch** at the slot boundary; branches of one slot that continue the same branch of the previous slot (their **parent**) are **siblings**.
- **Coverage and health:** the capital of the parent's state a branch's past cone consumes. A branch is healthy above 7/12 of the supply; only healthy branches advance the latest reliable branch (LRB).
- **Score:** sequencers build on whatever gives their next milestone the biggest score, the adjusted coverage of `kb/dag_semantics.md` §1.7, plus a tie-break term. Under shared coverage a branch's own delta counts only the content that chains holding more than half of what the parent consolidated took in; siblings that took in the slot's public content tie, and the tie-break term decides.
- **Capital of a sequencer:** its own balance plus the coverage frozen with it by delegations. Chain inflation of capital A is A / (M0 + slot) a slot, M0 = `minimumInflatableAmount0` ≈ 30.3M: about 10% a year.
- **The bonus rules in force today** (introduced by library upgrade 7; upgrade 8, the latest active, did not change them): sequencers bid a bonus of 1 mote to 5 PROX, sealed by commit and reveal; tied branches are ordered by σ·u − B; the bonus is paid instead of the winner's chain inflation.

## 2. Assumptions

Every guarantee below is argued against these, not against today's network:

- **The attacker** controls any share α of the capital, split over any number of chains, with any software; sees all public data at once and computes its own draws for any situation; publishes when it likes, to whom it likes, conflicting transactions included; may create content honest sequencers cannot take in; moves its own tokens between its chains freely (delegated coverage only as fast as delegations move).
- **The ledger** gives one VRF value per key and input (RFC 9381), counts delegated coverage once (the frozen-coverage bound), and keeps every token in one chain at the end of a slot.
- **Honest sequencers** hold most of the capital and run the reference rules; participation stays above 7/12 of the supply. Where the design relies on shared coverage, the attacker holds less than half of what the parent consolidated (less than 7/24 of the supply suffices).

If an assumption fails, only the bonus is affected: who collects it and which of the slot's transactions survive among siblings. Siblings share their history.

## 3. The rules

### 3.1 Eligibility gate (ledger)

A branch is valid only if

    U₂ < ⌊2^64 / 3⌋ = 6,148,914,691,236,517,205        U₂ = bytes 8-15, big-endian, of vrfProofToHash(the branch's stem VRF proof)

- The VRF message is the parent's VRF output and the slot, so a sequencer knows its eligibility as soon as it has chosen its parent, and can compute it for the following slot on the same parent too.
- One exemption: the first branch after genesis, on the genesis stem (slot 0), which distributes the initial supply; without it a new ledger folding the upgrade would fail to start two times in three. Every other branch, the bootstrap chain's included, passes the gate.
- The lottery (3.5) reads bytes 0-7 of the same output: the gate and the lottery are independent draws.

### 3.2 The bonus (ledger, D10)

The sequencer output of a branch carries **exactly** one slot of chain inflation on its predecessor's inflatable amount **plus 1 PROX**. It may not waive the chain inflation (a non-branch transition still may mint 0). No other output of a branch carries the bonus. The sealed bid of upgrade 7 is removed. This is invariant D10 of `kb/dag_semantics.md`: winning never costs the winner. Until this upgrade the ledger paid the bonus instead of the chain inflation.

### 3.3 Capital fields (ledger)

**What they are for.** The lottery (3.5) gives each branch a chance that depends on how much capital its sequencer has. That capital value must be:

- **checked by the ledger**, so that a sequencer cannot claim more than it has;
- **fixed before the draw is known**, so that nobody can add capital to a chain after seeing that the chain drew well (4.4 explains this);
- **readable from the branch transaction itself**, without searching the ledger state (invariant D9).

For this, every sequencer output carries three small fields. The sequencer writes them and the ledger checks them. Together they record how much capital the chain had at the two most recent moments it entered a new slot, and whether it won.

**The three fields.** They are elements 1, 2 and 3 of the sequencer output's extension tuple (the tuple at `seqExtensionConstraintIndex`, 6):

- **e1 (8 bytes): the capital the chain had when it entered the current slot.** "Capital" here is the inflatable amount of the output it came from: its own balance plus its frozen coverage at epoch 0, the same amount chain inflation is computed on (`_predecessorInflatableAmount`).
- **e2 (8 bytes): the same value one step earlier,** from the last slot before the current one in which the chain was active. It is the previous slot's e1, carried forward. On a branch, e2 holds instead the branch's capital for the lottery (below), so that the lottery reads it from the branch itself.
- **f (1 byte): 1 if the chain entered the current slot through its own branch,** which means that this sequencer won the previous slot; otherwise 0.

**How they are filled in.** Let P be the output a sequencer output consumes from its own chain (its chain predecessor):

| the new sequencer output is | e1 | e2 | f |
|---|---|---|---|
| the first output of a new chain | 0 | 0 | 0 |
| the first in a new slot, and a branch | the capital of P | the lottery capital: min(P.e1, P.e2), or 0 when P.f = 1 | 1 |
| the first in a new slot, and an ordinary milestone | the capital of P | P.e1 | 0 |
| a later milestone in the same slot | copied from P | copied from P | copied from P |

So the values are set once, when the chain moves into a new slot, and then copied unchanged through the rest of that slot. A branch's own e2 is never carried forward: the chain's next entry into a slot takes e1, not e2.

**How the lottery reads them.** A branch extends one milestone of its own chain, its chain predecessor P (rule R2, 3.4). The branch's capital for the lottery, which the ledger requires the branch to record as its own e2, is:

- **min(P.e1, P.e2)** when P.f = 0: the smaller of the chain's capital at its last two entries into a slot;
- **0** when P.f = 1: the chain won the previous slot and sits out this one (see below).

Taking the smaller value means that capital moved into the chain recently does not count yet, while capital moved out lowers the weight as soon as the chain enters its next slot. A chain therefore cannot raise its weight once the draw is known.

**Example.** A chain enters slot 100 with 1.0M PROX, so its outputs in slot 100 carry e1 = 1.0M. During slot 100 it receives a new delegation of 0.5M. It enters slot 101 with 1.5M, so its outputs in slot 101 carry e1 = 1.5M and e2 = 1.0M. Its branch at the start of slot 102 extends one of those outputs and has capital min(1.5M, 1.0M) = 1.0M. The new delegation counts from the branch after that.

**Size and layout.** The three fields add 17 bytes to each sequencer output. Element 0 of the tuple, the bid commitment of upgrade 7, stays in place and is no longer used.

**Sit-out.** The sequencer whose branch won slot s−1 has lottery weight 0 in slot s: it cannot win slot s by the draw, and it competes normally again from slot s+1. The reason is that the random input for every draw of slot s comes from that winning branch, so the sequencer that produced it must not benefit from it. Only one sequencer sits out in a slot. The eligibility gate (3.1) does not depend on it: the previous winner is eligible with the same chance as anyone else.

### 3.4 Capital enters early (ledger)

- **R1:** a milestone stamped after tick 102 (the pre-branch zone) must extend a milestone of the same slot, not the sequencer's own branch.
- **R2:** a branch must extend a non-branch milestone of the parent branch's slot or later.
- The bootstrap chain is exempt from R1 and R2.

### 3.5 The lottery term (node)

    C1 = ⌊S / 110⌋, C2 = 2·C1                    S the supply on the parent's stem
    g(x) = x · (1 − κ + κ·x/C1)     x ≤ C1        κ = 1/2
    g(x) = x                        C1 ≤ x ≤ C2
    g(x) = (1 − κ)·x + κ·C2         x ≥ C2

    u = (U + 1) / 2^64,  U = bytes 0-7, big-endian, of the branch's VRF output
    E = −log2(u)                                  in Q32.32 fixed point (Annex A)
    T = σ · g / (g + E · C1)                      σ = constBranchTieBreakSigma = 10 PROX

Every value is computed in integers, exactly as Annex A specifies, so that every node ranks branches identically. T replaces upgrade 7's σ·u − B as the branch's tie-break term in the score. A larger T is a smaller E/g. Equal T: compare E_a·g_b with E_b·g_a in 128 bits, then the **smaller E**, then the transaction ID. T = 0 for g = 0. Several eligible branches of weight 0 (the previous winner, a chain whose capital fields are not recorded yet, a chain with capital 0) all have T = 0; among them the smaller E decides, a uniform draw nobody can choose. The transaction ID comes last only because an issuer can grind it by varying the content.

### 3.6 Pruning across gaps (consensus)

A branch commit prunes the spent transaction records of every horizon slot from the previous branch's to its own (today: one slot, branch slot − 60), so a slot without a branch leaves nothing behind in the committed state.

### 3.7 Sequencer behaviour (reference sequencer `v3`)

- **Branching:** branch only when eligible (3.1) and above the minimum size. `produce_branches` becomes a no-op (read, ignored with a warning).
- **The previous winner as fallback:** an eligible sequencer that sits out (3.3) still issues its branch. With weight 0 it ranks below every eligible branch that took in the slot's content and wins only when it is the only eligible branch (or leads in shared coverage by more than the others' term), so it keeps such a slot from being empty. It counts among the N sequencers able to branch, so the empty-slot figures of 4.2 already include it.
- **After a slot with no branch:** an eligible sequencer branches from its own milestone of the parent's slot (R2 allows it).
- **Lazy sequencers.** In slot t a sequencer is **lazy** when it is ineligible for both t+1 and t+2 on the current parent and has no tag-along or delegation request waiting at its first move. A lazy sequencer issues two milestones:
  1. **entry** at tick 9: extends its chain and endorses the branch; its sequencer data carries the lazy flag;
  2. **vote**, once, in the pre-branch zone: extends its chain and endorses the heaviest milestones it holds.

  **A sequencer below the soft bound of upgrade 7** (less than 20,000 PROX of its own and less than 100,000 PROX of coverage, `QualifiesForBranch`) can never branch, so it is always lazy, whatever its draws. The same bound keeps it out of the pre-branch zone, so its vote goes out by tick 102. The bound itself is unchanged.

  It turns into a full sequencer (all milestones, no branch) for the rest of the slot as soon as a tag-along or delegation request arrives, or when its entry is not in the past cone of the leading lines by the time the eligible sequencers' closing milestones begin. Eligible sequencers prefer flagged milestones when choosing endorsements. A config key `sequencer.never_lazy` (default `false`) set to `true` turns laziness off.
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
  - **Uptime is counted by the node** from the agreed history: slot t counts when the state committed by the next branch on the latest reliable branch's lineage holds the sequencer's output produced by an ordinary milestone of slot t (one point lookup per branch and sequencer, `Branches.GetChainOutputFromBranch`). Milestones that were orphaned do not count; a lazy sequencer's entry milestone does. A slot without any branch counts as missing for every sequencer alike, so it does not change the ranking. The value is served with the sequencer list (`get_sequencers`); the wallet only reads it.
  - **Removed:** balance, the frozen-to-balance ratio, the transit count and the transit rate.
  - **The tag-along rating** is unchanged.
- **Placement** (consolidator, `proxi node delegate`, miner rewards, all through `SelectDelegationTarget`): no delegation that takes its target above C2 unless no other target is active; delegations with a target above C2 are re-delegated one at a time at the end of their freeze window, never breaking a freeze.
- **Sequencer:** capping its own size uses the existing `max_frozen` setting (about C2 minus its own balance). `proxi node seq info` shows the capital against the range, the marginal efficiency, eligibility for the next two slots and the lazy status; `proxi node seq set-params --bonus` is ignored.
- **Node monitor** (`api/monitor`, the sequencer table):
  - **added:** total sequencing capital (own balance plus frozen coverage, the capital of 3.3), the share of it that is delegated (frozen coverage / capital, in %), and uptime in % (the rating's N / 360);
  - **removed:** balance, bonus asked (meaningless once the bonus is fixed) and the number of delegations;
  - **kept:** name, chain ID, P% (the draw probability as a random delegation target), coverage delta, last active;
  - **sorting:** by capital, largest first (the default), or by the delegation rating.

## 4. Rationale and analysis

All numbers marked *illustration* come from simulations on a capital snapshot of 63 qualifying sequencers (82.3M PROX of capital, late November 2026). No rule depends on them.

### 4.1 The Nxt principle

The model is S. Popov, *A Probabilistic Analysis of the Nxt Forging Algorithm*, Ledger 1 (2016) 69-83, doi 10.5195/ledger.2016.46. Nxt's own rule (the smallest U/b wins, U uniform) gives a share b about b + b² of the wins and makes merging pay (Theorem 3.1). The paper's Exp-algorithm (the smallest |ln U|/b wins) gives each participant exactly its share of the weight, whatever the others hold, and splitting or merging changes nothing (section 3.1). The upgrade uses the Exp-algorithm on curved weights g(x): each sequencer wins exactly g(x)/Σg among the branches compared as equal, and the curve alone decides when splitting or merging pays. *Illustration:* without the curve, the largest sequencer's 15.92% of the weight won 15.91% of 200,000 simulated slots; Nxt's own rule would give it 17.22%.

### 4.2 The eligibility gate

**Purpose:** every qualifying sequencer branches every slot today, about 60 branches a slot, all but one orphaned after every node attached, scored and gossiped them. With the gate about C·N branch: 10 of 30 sequencers, 23 of 70.

**Shares:** the gate does not change who is likely to win in a network of similar-sized sequencers. *Illustration:* 70 in-range sequencers, C = 1/3, 60,000 slots: the smallest quarter wins 19.23% against 18.74% of the weight, the largest 32.04% against 32.34%. In a concentrated network, small chains gain a little, which fades as capital moves into the range.

**Empty slots:** with N branch-capable sequencers each online with probability a, a slot has no eligible branch with probability (1 − C·a)^N, independently from slot to slot.

| C | N | online | branches a slot | one empty slot every | two in a row every |
|---|---|---|---|---|---|
| 1/3 | 10 | 90% | 3.0 | 6 min | 3.6 hours |
| 1/3 | 30 | 90% | 9.0 | 5.3 days | 640 years |
| 1/3 | 50 | 90% | 15.0 | 18 years | never in practice |
| 1/5 | 30 | 90% | 5.4 | 66 min | 18 days |
| 1/5 | 50 | 90% | 9.0 | 2.4 days | 135 years |

C = 1/3 is designed against a floor of N = 30 at 90% availability. N counts only sequencers able to branch, and failures are correlated (one operator, one provider), so the floor is the number to keep, not the census.

**An empty slot costs one slot.** Slot s has no branch; no milestone can be issued in it (nothing in the slot to endorse, and bootstrap transactions start only when the LRB lags 3 slots). In slot s+1 each sequencer has a fresh draw on the same parent, and the eligible ones branch from their final milestones of slot s−1, carrying the delta the missing branch would have had. The cost is one slot of latency and one slot of chain inflation and bonus not minted, for everyone alike. Without the recovery rule of 3.7 one empty slot cost at least two, with weak recovery branches. Two empty slots in a row fall back to bootstrap transactions as today.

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

### 4.4 Capital and the curve

**The capital lag.** A sequencer knows its draw for slot s during slot s−1, and a group of chains can compute its draws conditional on winning the slot before. Capital read at entry into s−1 could be moved during s−1 into the chain that drew best. min(e1, e2) is fixed before the parent's VRF output exists: capital moved in later cannot raise it, capital moved away lowers it at once, and nothing is counted twice. The fields count slots of activity, so an empty slot zeroes nothing.

**Splitting and merging.** Under the Exp-algorithm the change in total chance when capital A+B splits into A and B has the sign of g(A) + g(B) − g(A+B):

| capital | 0.25·C1 | 0.5·C1 | C1 | 1.5·C1 | 2·C1 | 3·C1 | 4·C1 |
|---|---|---|---|---|---|---|---|
| gain from splitting in halves | −10% | −17% | −25% | −12.5% | 0 | +20% | +33% |

Below the range merging or attracting delegations pays, inside it nothing does, above it splitting or shedding delegations pays. A width factor of 2 is the smallest with which any holding of C1 or more can be cut into in-range pieces. *Illustration* (200,000 slots, sit-out included): 0.90M PROX wins 1.81% of slots as one chain and 1.20% as four; 7.24M wins 7.6% as one and 11.8% as four.

**The range.** It is a fraction of the supply, so the number of sequencers does not depend on it: with every sequencer in [S/k, 2S/k] and a share p of the supply participating, there are between p·k/2 and p·k of them. k = 110 gives 47-105 sequencers at p = 0.85-0.95, likely the lower part (each sequencer costs a machine), the target being 50-100 throughout the mining period. The range is 0.90-1.81M PROX at 100M supply and 10-20M at 1.1 billion. The largest in-range sequencer holds at most about 2.1% of the competing capital; a healthy branch needs at least 32 of them.

### 4.5 What the lottery guarantees

- Exact shares g(x)/Σg among the branches compared as equal, for any distribution.
- The sit-out adds at most b²/(1+b) of the slots as a reason to split, for a share b: under 0.05 percentage points for an in-range sequencer.
- Suppressing own branches to choose the next seed needs two or more winning draws in one slot (probability below α²), helps for one slot, and the seed-setting chain sits out. The seed also decides the next slot's eligibility, so a group can choose a seed that makes its own chains eligible; the same bound applies. *Illustration:* +11% relative for a group with 63% of the capital, 0-8% for groups of 1-12%.
- Moving tokens between own chains to follow the draws pays only after two own wins in a row: order α³.
- Duplicate branches of one chain give no extra draw.
- **The band:** T is below σ = 10 PROX, so it can overturn a shared-coverage lead below σ, not exactly in proportion to g. Exactness holds for exact ties of shared coverage, which complete siblings have.

### 4.6 Why the lazy vote and R1/R2

- **The vote:** under shared coverage, content counts only if a majority of capital has a latest milestone containing it. With two thirds of the capital lazy and stopping at its entry, most content would count as not shared, every sibling would tie, and the lottery would choose among incomplete branches too. The vote makes each lazy chain's latest milestone contain the consolidated slot.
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

Function codes are finite and never freed (327 of 703 EasyFL-bodied codes free); replacing a body keeps the code. Every rule goes into an existing function of the same arity, in a new `ledger/def/upgrade9.easyfl`:

| Rule | Function whose body is replaced | Helpers |
|---|---|---|
| fixed bonus (3.2) | `_chosenBranchBonus`: the literal 1,000,000 motes. Name kept, with a comment. | — |
| bonus on top (3.2) | `_expectedInflationAmount`: for a branch's sequencer output, `chainInflationOneSlot` on the predecessor plus `_chosenBranchBonus`. `_validInflationAmount` already requires a branch to match exactly; the cumulative chain inflation (output inflation less the bonus) and cumulative bonus counters stay correct. | `chainInflationOneSlot`, `_predecessorInflatableAmount`, `slotOfInputByIndex` |
| no sealed bid | `_sealedBidRevealed`: always true. `constBranchSaltTxConstraintIndex` and `_branchSalt` stay, unused. | — |
| capital fields (3.3) | `_seqExtensionShape`: also checks elements 1-3 | `_selfSeqExtension`, `_predSeqExtension`, `selfChainPredInputIndex`, `slotOfInputByIndex`, `_inputSameSlot`, `isBranchTransaction`, `_predecessorInflatableAmount` |
| R1 (3.4) | `checkPreBranchConsolidationTicks`: the chain predecessor is not a branch | `_predIsBranch`, `_selfChainID`, `constBootstrapChainID` |
| R2 and the gate (3.1, 3.4) | `_branchInputs`: the chain predecessor is a non-branch output of the parent's slot or later; bytes 8-15 of the stem's VRF output below the constant | `_predIsBranch`, `slotOfInputByIndex`, `_consumedIsStem`, `vrfProofToHash(vrfProofOnSuccessor)`, `slice`, `lessThan` |

The constants C1/C2 (k = 110), κ and the lottery live in Go release constants, not in the library; σ stays `constBranchTieBreakSigma`.

### 5.2 Node and sequencer

- **Lottery term:** replaces σ·u − B in `ledger.TieBreakScoreTerm`, `ledger.TieBreakKey`, `attacher.scoreBonusAdjustment` and the exact tie-break of `core/vertex/cmp.go`, from slot X; the bonus is taken out of the score whether consumed or not (`TieBreakOffset` to settle). The curve g, the draw E and the term T are computed exactly as Annex A specifies, in integers (128-bit intermediate products, log2 in Q32.32); the annex's test vectors are unit tests.
- **D9:** every value read is carried by the branch itself (the lottery capital, its e2; the parent's supply, its stem's supply less the slot's inflation; its VRF proof), so a node holding only the stored branch ranks it like one holding the transaction; nothing is summed over the state.
- **Pruning across gaps:** `core/core_modules/branches/branches.go`, the txID pruning.
- **Uptime for the rating** (3.8): computed in the API from the last 360 branches of the latest reliable branch's lineage, a point lookup per branch and sequencer; served in `get_sequencers`. The rating itself (`ledger/txbuildercore/seq_rating.go`) drops balance, the frozen-to-balance ratio and the two transit criteria, and excludes a cut of 0.
- **Monitor** (3.8): `api/monitor/monitor.go` (the sequencer rows: capital, delegated share and uptime instead of balance, asked bonus and the delegation count) and `monitor.html` (the columns and the two sort orders).
- **Sequencer `v3`,** every change switched on at slot X (no new sequencer version): the gate in the branch proposer; recovery after an empty slot (relaxing `OUT_OF_REACH` in `sequencer/v3/task/proposer_base.go`); lazy mode replacing `noBranchMode`'s healthy-and-referenced stop and `rollSlotWithoutBranch`; flagged milestones ranked first in `sequencer/v3/factory`; R1/R2 respected by the branch builder and the zone proposers (check the bootstrap and restart paths against the exemption); the synced test tolerating one empty slot.
- **Sequencer data** (the lazy flag among it) is parsed once when first read and cached in the vertex.
- **Capital fields** are written on every sequencer output from the release on (valid before X), so the first branches after X find them.

### 5.3 Activation

X is tentatively slot 424000, Monday 2026-12-07 12:34:59 UTC. One release lists the upgrade at slot X: the gate, the bonus, the capital fields, R1, R2, the lottery, pruning across gaps and the sequencer changes switch on together. Shared coverage is already in force. Wallet and rating changes ship in the same release and apply at once.

### 5.4 Tests and rehearsal

- **Ledger:** the gate at its boundary; the bonus exact (one mote more or less refused); D10 (chain inflation plus the bonus accepted; the bonus alone, chain inflation alone, or 0 plus the bonus refused; a non-branch transition with exact inflation or 0 accepted); R1 and R2 including the bootstrap exemption; the capital fields in every row of 3.3; all before and after X; a genesis that folds the upgrade.
- **Node:** the curve, log2 and T against the test vectors of Annex A; the uptime count (a sequencer with orphaned milestones, with a lazy entry, across a slot without a branch); several weight-0 eligible branches ordered by the smaller E, not by transaction ID; an eligible previous winner's fallback branch winning only as the sole eligible branch; exact shares and the splitting table as statistical tests; an empty slot recovered in the next slot, with non-zero weights and pruning of the skipped slot; lazy sequencers (entry and vote only; reverting on a request and on an entry left out; eligible sequencers preferring flagged entries; shared coverage still holding the slot's content with most sequencers lazy; `sequencer.never_lazy` set to `true`); `produce_branches` without effect.
- **Rehearsal:** a local network with an attacking group (several chains, under half of the capital) hiding content, duplicating branches and trying the variants R1 and R2 refuse; old and new builds across X; rolling restarts; forced empty slots (a test build with C small).

## Parameters

| Parameter | Value | Where |
|---|---|---|
| gate constant C | 1/3 (U₂ < 6,148,914,691,236,517,205) | ledger, `_branchInputs` |
| bonus | 1 PROX = 1,000,000 motes, on top of chain inflation | ledger, `_chosenBranchBonus`, `_expectedInflationAmount` |
| pre-branch zone start | after tick 102 | ledger (upgrade 2) |
| range divisor k | 110 (C1 = S/110, C2 = S/55) | node constant |
| curve strength κ | 1/2 | node constant |
| σ | 10 PROX | ledger constant, `constBranchTieBreakSigma` |
| design floor | N = 30 branch-capable sequencers at 90% availability | — |

## References

- S. Popov, *A Probabilistic Analysis of the Nxt Forging Algorithm*, Ledger 1 (2016) 69-83, doi [10.5195/ledger.2016.46](https://doi.org/10.5195/ledger.2016.46).
- RFC 9381, Verifiable Random Functions.
- `kb/dag_semantics.md` (D9, D10, §1.7), `kb/shared_coverage.md`, `kb/inflation.md`, `kb/sequencer_rating.md`, `kb/library_upgrade7.md`.

## Annex A: the lottery in integer arithmetic

Every node must rank branches identically, so the lottery term is computed with integers only, never with floating point, whose rounding can differ between machines. This annex fixes every step; any implementation that follows it gives the same bits. Amounts are in motes (1 PROX = 1,000,000 motes).

### A.1 Q32.32

A Q32.32 number is an unsigned 64-bit integer read as a fraction with 32 bits after the binary point: its value is the integer divided by 2^32. The upper 32 bits hold the whole part, the lower 32 bits the fraction. Examples: 1.0 is 4,294,967,296 (2^32), 1.5 is 6,442,450,944, 0.25 is 1,073,741,824. The draw E is always between 0 and 64, so it fits with room to spare.

### A.2 The draw E

Input: U, the first 8 bytes of the branch's VRF output read as a big-endian unsigned 64-bit integer. The draw is u = (U + 1) / 2^64, in (0, 1], and E = −log2(u) = 64 − log2(U + 1). Computed as E_q, E in Q32.32:

1. If U = 2^64 − 1, then E_q = 0. Stop.
2. V = U + 1, between 1 and 2^64 − 1.
3. **Whole part:** k = (bit length of V) − 1, so that 2^k ≤ V < 2^(k+1); k is between 0 and 63.
4. **Mantissa:** M = V shifted left by 63 − k. M is between 2^63 and 2^64 − 1 and stands for m = M / 2^63, a number between 1 and 2.
5. **Fraction bits,** 32 rounds, each producing one bit from the most significant:
   - S = (M × M) shifted right by 63 (a 128-bit product; the shift truncates);
   - if S ≥ 2^64, the bit is 1 and M = S shifted right by 1 (truncating); otherwise the bit is 0 and M = S.
6. L_q = (k shifted left by 32) OR (the 32 fraction bits): log2(V) in Q32.32, rounded down.
7. E_q = (64 shifted left by 32) − L_q.

**Precision.** Because L_q is rounded down, E_q is never below the exact value and exceeds it by at most a few units of 2^−32 (at most 2 in the vectors below). Exactness does not matter for fairness at this level; identical results on every node do, and the steps above are deterministic.

### A.3 The curve g

With C1 = ⌊S / 110⌋, S the supply on the parent's stem in motes, C2 = 2 × C1, and x the branch's capital in motes (3.3):

- x ≤ C1: g = ⌊(x × C1 + x × x) / (2 × C1)⌋
- C1 < x ≤ C2: g = x
- x > C2: g = ⌊(x + C2) / 2⌋

The products need 128 bits. These are the formulas of 3.5 with κ = 1/2, written so that every division is the last step.

### A.4 The term T and its ties

- T = ⌊σ × g × 2^32 / (g × 2^32 + E_q × C1)⌋, with σ = 10,000,000 motes; T = 0 when g = 0. Products in 128 bits.
- Between two branches a and b with equal T, a ranks first when E_a × g_b < E_b × g_a (128-bit products; this means a has the smaller E/g); if the two products are equal, the branch with the smaller E_q ranks first; if those are equal too, the branch with the smaller transaction ID.

### A.5 Test vectors

**The draw E** (the last column is the floating-point value, for orientation only):

| U (hex) | E_q | E_q / 2^32 | −log2((U+1)/2^64), float |
|---|---|---|---|
| 0x0000000000000000 | 274877906944 | 64.0000000000 | 64.0000000000 |
| 0x0000000000000001 | 270582939648 | 63.0000000000 | 63.0000000000 |
| 0x0000000000000002 | 268070544839 | 62.4150374995 | 62.4150374993 |
| 0x0000000000000003 | 266287972352 | 62.0000000000 | 62.0000000000 |
| 0x00000000FFFFFFFF | 137438953472 | 32.0000000000 | 32.0000000000 |
| 0x0000000100000000 | 137438953471 | 31.9999999998 | 31.9999999997 |
| 0x5555555555555555 | 6807362106 | 1.5849625007 | 1.5849625007 |
| 0x7FFFFFFFFFFFFFFF | 4294967296 | 1.0000000000 | 1.0000000000 |
| 0x8000000000000000 | 4294967296 | 1.0000000000 | 1.0000000000 |
| 0xAB54A98CEB1F0AD2 | 2488332353 | 0.5793600234 | 0.5793600232 |
| 0xBFFFFFFFFFFFFFFF | 1782572487 | 0.4150374995 | 0.4150374993 |
| 0xFFFFFFFF00000000 | 2 | 0.0000000005 | 0.0000000003 |
| 0xFFFFFFFFFFFFFFFE | 1 | 0.0000000002 | 0.0000000000 |
| 0xFFFFFFFFFFFFFFFF | 0 | 0.0000000000 | 0.0000000000 |

**The curve g,** with S = 99,484,886 PROX, so C1 = 904,408,054,545 motes:

| x (motes) | x / C1 | g (motes) |
|---|---|---|
| 0 | 0 | 0 |
| 1000000 | 0.0000011 | 500000 |
| 452204027272 | 0.5 | 339153020453 |
| 904408054545 | 1 | 904408054545 |
| 904408054546 | 1 | 904408054546 |
| 1808816109090 | 2 | 1808816109090 |
| 1808816109091 | 2 | 1808816109090 |
| 3617632218180 | 4 | 2713224163635 |
| 1000000000000000 | 1105.7 | 500904408054545 |

**The term T,** with σ = 10,000,000 motes and the same C1:

| g (motes) | U (hex) | E_q | T (motes) |
|---|---|---|---|
| 904408054545 | 0x5555555555555555 | 6807362106 | 3868528 |
| 904408054545 | 0x7FFFFFFFFFFFFFFF | 4294967296 | 5000000 |
| 1808816109090 | 0x5555555555555555 | 6807362106 | 5578858 |
| 452204027272 | 0xAB54A98CEB1F0AD2 | 2488332353 | 4632374 |
| 0 | 0x0000000000000000 | 274877906944 | 0 |

The vectors were produced by an independent reference implementation in Python with exact integer arithmetic, checked against floating-point logarithms.

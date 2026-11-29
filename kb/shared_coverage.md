# Shared coverage: no gain from withholding

> **SPEC — built 2026-11-28/29 on `feat/shared-coverage`, release v1.8.2, activation slot 373000 (Tuesday 2026-12-01 11:30:59 UTC). Node release only: no ledger change, no EasyFL symbol.** From the activation slot a branch's score counts its delta only over its shared part: the content that chains holding, together, more than half of what the previous branch consolidated took in. Binding definitions in `kb/dag_semantics.md` §1.7 (shared part of a branch's delta) and D9 (consensus reads no aggregate of the ledger state), both approved by the user (2026-11-28, revised 2026-11-29).

## Summary

Every slot several sequencers produce a branch, and one of them becomes part of the agreed history; its sequencer receives the branch bonus. Sequencers choose what to build on by a **score**, a measure of how much of the ledger's capital a branch has brought together (`kb/coverage_adjustment.md`).

A branch could raise its score with content its rivals could not see or include, for example its own milestones kept hidden until the last moment of the slot. This release changes the score so that **a branch's content from the last slot counts only if chains holding, together, more than half of what the previous branch consolidated took it in.** The reference is carried by the previous branch itself, so the score is the same for every sequencer and stays a fixed function of the branch's history.

For operators nothing changes to configure. A sequencer that hides its content or carries private extras no longer wins with them. Among the branches that took in the slot's public content, the tie-break decides, as it already does when branches tie exactly. Finality, branch health and the choice of the final history are not affected.

## Terms

- **Slot:** about 10.24 seconds, 128 **ticks**. A sequencer issues several **milestones** in a slot and one **branch** at its start.
- **Sibling branches:** the branches of one slot that continue the same branch of the previous slot (their **parent** P). They share all earlier history and differ only in what they took in from the last slot.
- **Classical coverage** decides validity, health and the latest reliable branch. The **score** (the adjusted coverage of `kb/dag_semantics.md` §1.7) decides what sequencers build on.
- **Coverage delta of P**, written D: the classical coverage P consolidated, as declared on P's stem; the value D8 starts from.
- **Weight of a chain:** the coverage (balance plus adjusted frozen coverage) of the sequencer output its latest milestone produces.

## 0. Assumptions (worst case)

The design is argued against the worst behaviour we can imagine, not against how the network behaves today.

**An attacker may:**
- **ADV1.** Hold any share of the supply below 7/24 (about 29%), split over any number of chains, coordinated, with any software. Exactly: its holdings (balance plus the frozen coverage it commands) stay below D/2. A healthy P consolidated at least 7/12 of the supply, so the 7/24 bound suffices.
- **ADV3.** Choose when to publish its transactions, publish them to some nodes only or never, publish several conflicting branches or milestones of one chain, and delay honest messages to some nodes.
- **ADV4.** Create content that honest sequencers do not or cannot take in: its own payments, conflicting transactions, transactions published late.

**The ledger guarantees:**
- **L2.** Delegated coverage is counted once, under the frozen-coverage bound of library upgrade 7.
- **L3.** A token is in exactly one chain at the end of a slot.
- **L4.** No sequencer milestone is stamped after tick 119 (library upgrade 7).

**Honest participants are assumed to satisfy:**
- **H1.** The honest chains that take part in a slot weigh, together, more than D/2, and their sequencers run this release from the activation slot. They need not branch: a sequencer that only issues milestones counts fully when a branch takes in its milestones.
- **H3.** Participation stays above 7/12 of the supply. Below that no branch is healthy, whatever this release does.

**If an assumption fails,** only the bonus is affected: who collects it, and which of the slot's transactions survive among siblings. Siblings share their history, so finality, branch health and the choice of the final history do not depend on any of this.
- An attacker at or above D/2 decides the bonus.
- If honest capital goes quiet in a slot, or D carries much value that supports nothing (payments, unfrozen delegations), the shared part shrinks for everyone and the tie-break decides among more siblings. The attacker still gains nothing.

## 1. Why

### 1.1 Withholding

A sequencer hides its chain's milestones for a slot and publishes them only in its last ticks, after which no honest milestone can take them in (L4). Its next branch then contains its own capital, which no other branch could take in, and wins by exactly that amount, whatever the bid or the draw. The upgrade 7 check against withholding (`withheldBranch`) looks only at whether the final milestone arrived after the slot ended, and is passed.

### 1.2 Why not the ledger, arrival times or a band

- **The ledger** sees timestamps, never when something was published. Every ledger rule considered is evaded by an attacker with a few chains: treating close coverages as ties is beaten by a bigger hider; leaving the issuer's own chain out still lets the hider win by the honest issuer's capital; requiring another chain to have endorsed the issuer's chain is met by a sister chain; restricting what the last ticks may consume does not touch withholding, which is done with publication times: hidden milestones are stamped like honest ones and only their publication is held back. Any timestamp pattern an attacker uses is also a valid honest one. The only trace withholding leaves is that nobody else took the content in.
- **Arrival times:** an attacker publishes just inside any deadline, and sequencers see different times; restarts and clock errors would need guards.
- **A tie band** (coverages within σ treated as equal): an attacker sizes its lead to beat any band, and a band wide enough would reorder many honest slots.

What an attacker below D/2 cannot fake is how much honest capital holds a piece of content.

## 2. The rule: shared coverage in the score

### 2.1 The score

Only the part of the score a branch contributes from its own delta changes. A sequencer keeps building on whatever gives its next milestone the biggest score.

**Before the activation slot** the score of a branch B of slot s with parent P is

    score(B) = classical coverage of P, decayed to slot s  +  adjusted delta of B  +  tie-break term

**From the activation slot** the branch's own delta is counted over its **shared part** only:

    score(B) = classical coverage of P, decayed to slot s  +  adjusted delta of B over its shared part  +  tie-break term

Milestones built on B keep the earlier rule. The tie-break term is library upgrade 7's σ·u − B until library upgrade 9, its lottery from then on; the rule works with either.

### 2.2 The shared part

All read from B's past cone and from what P carries (`kb/dag_semantics.md` §1.7):

- **Reference D:** the coverage delta of P, as declared on its stem, not halved.
- **Latest milestone of a chain:** its milestone in B's delta descending from P with the latest timestamp, B and B's chain predecessor excluded: for B's own chain it is the milestone before its final. No sibling can contain another issuer's final (L4, and an endorsement is at least a tick younger than what it endorses), so counting it would weigh content with the issuer's own capital in its own branch only, a capital advantage the rehearsal measured (a third of D won 11 of 48 slots against about 3 expected). A past cone is conflict-free, so it holds one line of each chain; a forked chain has one latest milestone in B, not two.
- **Weight of a chain:** the coverage of the sequencer output its latest milestone produces, at that milestone's timestamp.
- **Support of a transaction** M of B's delta: the sum of the weights of the chains whose latest milestone's past cone contains M. It may exceed D.
- **Shared:** twice the support above D. Whatever a shared transaction builds on is shared too, so the shared part is a consistent piece of history; its adjusted delta is computed as before, over that piece. B itself is not a member, and the tie-break term takes P's bonus back only when P's sequencer output is consumed by a member. With D zero nothing is shared.

The score is computed once, when the branch is attached, and kept.

**Why the reference is carried by P.** If support were divided by the weight of the chains B happens to contain, an attacker could build a branch containing only a few honest chains, small enough that its own weight is the majority inside the branch, and its private content would count as shared. With D fixed by P, nothing B includes or leaves out changes it.

**Why P's coverage delta (D9).** The consensus path reads no aggregate of the ledger state (`kb/dag_semantics.md` D9): the state grows without bound, while what consensus reads must stay bounded by the cone. A first build read the active capital from P's state, a scan of every chain; it was replaced. P's coverage delta is on P's stem, is the same kind of value as the score, and has a hard floor: a healthy P consolidated at least 7/12 of the supply. Extrapolating the active capital from P's slot inflation was considered too; it needs a rate conversion, misses chains below the inflation floor and has no such floor.

### 2.3 What follows, with no further rule

- Every sibling that consolidated the slot's public content has the same score apart from the tie-break term. The tie-break picks among them, and every sequencer maximising its score builds on that choice.
- A sibling with extra private content gains nothing from it. A sibling that consolidated less scores lower.
- `withheldBranch` (`sequencer/v3/factory/withholding.go`) is off for branches from the activation slot: its cases (capital entering from too far back, a final milestone arriving after the slot ended, conflicting bids) are all private content.
- Branches on different parents, which are rare, compare as before: their inherited coverage differs, and each shared part is measured against its own parent's D.

**Untouched:** classical coverage keeps every role it has: validity, eligibility, branch health, the latest reliable branch, the stored values and D8. The latest reliable branch may, for one slot, be a branch sequencers did not build on (a hider's, classically heavier). The next slot's branches carry the slot's consolidation, and D8 then settles on them, the same relation between the two metrics sequencer `v3` already has.

## 3. What it guarantees (worst case)

- **Private content buys nothing.** Content held only by the attacker's chains has support at most its holdings, below D/2, so it adds nothing. This holds for content published late, never published, or published on time but impossible for others to take in, and whatever the attacker's branch contains or leaves out. A chain's weight is visible only through its own milestones, and honest milestones are stamped by tick 119 (L4), so none contains content published later.
- **The tie-break decides among all complete siblings.** Every branch that consolidated the public content of the slot ties on score apart from the tie-break term, whatever extras it or its rivals carry.
- **Honest content stays shared** in a branch that consolidated the honest chains: its support is the weight of the honest chains whose latest milestone in that branch contains it, above D/2 under H1. The attacker can neither change D nor remove anything from an honest branch's past cone.
- **Forked chains and duplicate branches gain nothing:** one line of each chain in any past cone, and a branch's own chain counts once.
- **No capital advantage among complete siblings:** every chain counts in every sibling only through milestones any sibling can contain, so the issuer's own capital does not lift content in its own branch; siblings differ only by what their finals collected from others.
- **Deterministic and bounded.** The score depends only on the branch's past cone and on values P carries: no clocks, no arrival times, no view, no read of the ledger state beyond what the classical coverage already does.
- **Graceful when capital goes quiet.** Support drops for all content alike; in the extreme every sibling's shared part is empty and the tie-break decides. The attacker still gains nothing.
- **Not covered, by assumption:** an attacker at or above D/2; hiding so much capital that honest branches become unhealthy, an attack on liveness that exists regardless of this rule.

## 4. Cost

Once per branch, at attachment: each chain's latest milestone in the branch, one walk of the delta per chain to sum the support (a few hundred transactions, a few dozen chains), and the adjusted delta over the shared part, a second pass of the existing computation. No state access.

## 5. Monitoring

`proxima_lrb_parent_not_heaviest_total` counts the branches of the latest reliable branch's lineage whose parent is not the branch with the most classical coverage of its slot, and a `[shared score]` log line names that parent, the heavier sibling, its lead and both scores.

## 6. Activation and release

- **Node release v1.8.2, activation slot 373000** (Tuesday 2026-12-01 11:30:59 UTC): before it the score is computed as before; from it, as in 2.1. Every node of the release switches at the slot together (`attacher.SharedScoreActivationSlot`).
- **After library upgrade 8** (slot 357000), so that two changes do not stack.
- **Adoption.** The guarantee needs H1. Unlike a library upgrade, nothing forces a node to upgrade; library upgrade 9 later makes it hold by construction.
- **A mixed network.** A sequencer on an older release still ranks a branch with private content first at its first move. With most of the capital building on another sibling it switches during the slot, or the next slot settles it, since D8 favours the lineage that consolidated the slot. Expect more split slots until outside operators upgrade.

## 7. Tests and rehearsal

- **Unit tests** (`tests/shared_score_test.go`, constructed histories of five equal chains): a hidden own chain, before and after the activation slot; a hidden sister chain taken in by the issuer's final milestone; a payment only the issuer takes in; a sequencer with two branches and a forked chain; an incomplete honest branch; an attacker's branch with only one honest chain; three of five chains quiet (graceful tie, and the tie-break term unchanged by an unshared consumption of P's output).
- **Core changes under `-race`**; `tests/` one at a time.
- **Rehearsal:** a local network with a mimic hiding its own chain until tick 120 and a sister pair hiding both of theirs, old and new builds mixed across the activation slot, rolling restarts; measured: the mimics' wins and strict leads, split slots, missed finals, the honest share of wins.

## 8. Implementation

- `core/attacher/attacher.go`: `SharedScoreActivationSlot`; `finalScore` reads D from P's branch data for a branch from the slot; `scoreBonusAdjustment` takes back P's bonus only when its output's weight was counted.
- `core/vertex/past_cone.go`: `AdjustedCoverageDeltaRaw(txTs, reference)` and `sharedPart`.
- `sequencer/v3/factory/first_move.go`: `withheldBranch` only for branches before the slot.
- `node/node.go`: the counter and log line (`checkParentsHeaviest`); unrelated but in the same release, `checkFrozenCoverage` reads the tippool's sequencers through the delegations' target index, on a private reader, under a budget and a cap per sequencer.

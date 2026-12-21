# Resilience: spam and DDoS protection, survivability, recovery

How a Proxima node and the network as a whole stay alive under hostile or merely
excessive load: what the design assumes an attacker can do, the layers that
answer each of those, the order in which a node gives things up as pressure
rises, and how it gets back to normal afterwards.

The second half is a reference inventory of every gate — everything that can
reject, defer, drop, rate-limit or slow a transaction — with what tunes it and
which layer owns it. It is also the place to start when a node is shedding load
and you need to know **which** gate is doing it: see
[Which gate is dropping my transactions](#which-gate-is-dropping-my-transactions).

Every value here was verified against `develop`. Fixed size and count ceilings
that do not depend on load are in [`ledger/limits.md`](../ledger/limits.md).

---

# Part I — Architecture

## 1. What the design has to survive

Proxima's attack surface is unusual, and the differences are what shape the
defence.

**There is no global mempool and no block proposer.** Nothing accumulates
pending work waiting for someone to select from it, so the classic
"fill the mempool" attack has nothing to fill. A sequencer node keeps a backlog
of transactions that tag along to *its* sequencer, and that is the closest thing
to a mempool in the system — bounded, local, and useless to an attacker who is
not paying that sequencer.

**There is no leader and no committee.** There is no rotating proposer to
predict and target, and no quorum whose availability the network depends on.
Taking down any one sequencer removes one participant, not a turn in a schedule.

**Every transaction is a write to the shared graph**, so the ability to write is
exactly the thing that must be rationed. That rationing is economic: it lives on
the ledger, not in the node.

Against that, four adversary goals and one non-adversarial one:

| Goal | Shape of the attack | Answered by |
|------|--------------------|-------------|
| **Spam** | Many valid, cheap, useless transactions | Ledger cost of writing (§2.1), per-sender pace (§2.2) |
| **Asymmetric work** | One transaction that makes a node do unbounded work | Bounded work per transaction (§2.3) |
| **Resource exhaustion** | Drive memory or disk to the limit | Shed rather than queue (§2.4), TTLs and the memDAG backstop, memory watchdog |
| **Liveness / isolation** | Prevent a node from catching up, or split it onto a fork | Recovery loops (§5), fork re-anchoring, branch health |
| **Honest overload** | A legitimate load spike, a restart under load, a slow disk | Graceful degradation (§4) |

## 2. The five principles

### 2.1 The cost of writing is on the ledger, not on the node

The first line of defence is not a rate limiter, it is economics. To emit a
transaction an attacker needs tokens, and three ledger rules turn that into a
real cost:

- **The dust rule.** Every produced output must carry a minimum storage deposit,
  computed from its *effective* size — the UTXO's own bytes plus the trie rows
  its index-values entries will occupy. A plain sigLock output is 49 bytes,
  effective size 117, and must hold **9,250,000 motes**. Spam that creates
  outputs therefore locks up capital per output, permanently, for as long as the
  output exists.
- **Sender must be known.** The first transaction from a holder ID that owns
  nothing in the latest reliable branch is refused outright. A fresh identity is
  not free; it must first be funded by someone who is already known.
  **Mining transactions are exempt** — a miner's holder ID is by construction
  not on the ledger yet — and pay with proof of work instead, enforced by the
  `mineLock` covenant. A branch faces a check of its own instead: its signer
  must control the chain it claims (§7).
- **Transaction pace.** A holder may not issue transactions closer together than
  the ledger pace — 12 ticks normally, 3 for sequencer transactions. Buying more
  throughput means buying more funded identities, each of which had to be funded
  by an existing one.

Together these mean the flood rate an attacker can sustain is bounded by capital
committed on the ledger — or, on the mining path alone, by hashrate — and every
node computes that bound identically because it is a ledger rule. This is the same Sybil-resistance argument the consensus
itself rests on, reused for spam.

### 2.2 Identify the sender before spending work

Every Proxima transaction carries **exactly one signature**. That is a
deliberate design choice, and spam prevention is one of its reasons: one
signature means one unambiguous **holder ID**, so per-sender accounting is
possible at the very edge of the node, before any expensive work.

The reception path is ordered cheapest-first so that the work an attacker can
force per message stays small:

```
dedup (map lookup)  →  parse (structure)  →  prefix check  →
time bounds  →  signature (stage 2)  →  sender pace (ring buffer)
```

The sender pace check comes *after* signature verification, although it is the
cheaper of the two. It records the timestamp under the holder ID the transaction
names, and before the signature is verified that ID can be anyone's: a
transaction naming another holder would take a place in that holder's pace and
make its own next transaction look too close. The transaction ID does not
commit to the signature data, so a failure at stage 2 condemns the bytes, not
the ID: the copy is dropped and the ID is not marked invalid.

### 2.3 Bound the work one transaction can cause

A transaction does not only cost what it is; it costs what it *drags in*. Its
past cone must be solidified, which can mean pulling dependencies from peers,
which pull further dependencies. Left unbounded, one crafted transaction pointed
at an ancient part of the graph would make a node materialize the entire history.

Three bounds close that:

- **Attachment cost budget** (550, a ledger constant): the total cost of the
  directly-reachable past cone plus the transaction's own inputs and outputs. It
  is set just above the cost of a maximal transaction (256 inputs, 256 outputs),
  so honest traffic never meets it. Crossing it makes the transaction **Bad** —
  invalid, not merely deferred. From `DepositExemptOutputCostFromSlot` a produced
  tag-along or sendWithDeadline output costs 10 (`DepositExemptOutputCost`), in
  sequencer transactions too: such an output pays no storage deposit, so the
  budget bounds how many of them one milestone brings into the state (about 55,
  about 35 under the sequencer's tag-along share). The stem output costs 1.
  Sequencer transactions in the past cone cost nothing; the milestone being
  attached counts its own cost. An unsolicited non-sequencer transaction whose own
  cost, a lower bound of any past cone holding it, exceeds the budget is dropped
  at ingress (counter `over_budget_drop`).
- **Recursive pull depth cap** (50 branches with forward sync, 500 without): how
  far back the solidification walk may go. It applies to branch dependencies
  only, and applies *even when the branch is available locally*, because
  otherwise one far-ahead milestone makes the walk rebuild the whole branch chain
  back to genesis out of the local txstore. This was the 2026-06-14 lagging-node
  wedge.
- **Pull patience** (30 attempts, 2 s apart): a dependency that never arrives
  eventually ends the attacher instead of pinning it forever. It ends it without
  a verdict: the milestone stays restartable, and the dependency is pulled again
  by the next attacher that needs it. A Bad verdict there passed to every
  milestone built on it and wedged a node that lost its peers for a few minutes
  until it was restarted (2026-11-29).

The depth cap is deliberately a **pure constant** given the configuration. The
attacher knows nothing about forward sync, the LRB or any frontier — depth is
the only thing bounding the backward pull, and the only base case that
terminates the recursion is "dependency already in committed state". Coupling
this to a moving frontier caused the 2026-06-20 freeze.

### 2.4 Shed, don't queue — and stay a good citizen while shedding

This is the load-shedding property the whole design leans on, and the ordering
in the reception path is what makes it safe.

By the time a node decides whether to attach an unsolicited transaction, it has
**already persisted it to the txstore and already gossiped it to peers**.
Dropping it therefore:

- **loses no data** — the bytes are on disk, and any past cone that later turns
  out to need the transaction can pull it back;
- **does not harm the network** — the node has already relayed it, so its
  neighbours see it whether or not this node had capacity to attach it.

An overloaded Proxima node is still a useful relay and a useful archive. That is
why the node can afford to drop aggressively, and why dropping is the *first*
tool it reaches for rather than the last.

The one exception is the class of transactions that cannot be pulled back:
this node's **own sequencer milestones** (nobody else will offer them) and, on a
sequencer node, the tag-alongs **targeting its own sequencer** (that set is its
mempool). Both are exempt from shedding.

### 2.5 Degrade in a defined order, and fail loudly

Every remaining pressure valve is arranged so that the node gives up the least
valuable thing first and the network's integrity last (§4). When nothing is left
to give up, the node **shuts down gracefully** rather than wedging silently or
being OOM-killed: at 100% memory stress. A wedged node that looks alive is worse
than one that exits, because the operator does not learn about it. Nothing a peer
sends can trigger the shutdown, though: the branch chain an attacher walks is
whatever a peer chose to send, so hitting the depth cap without sync sources
aborts that attacher with an error in the log, not the node.

## 3. Where the defences sit

```
peer gossip ─┐
             ├─►  ingress  ─►  txinput_queue  ─►  attach gate  ─►  clock
API ─────────┘     §6            §7                 §8              §9
                 size, peer      dedup,            shed under      defer until
                 identity,       signature, pace   pressure        ledger time
                 protocol id                          │
                                                      ▼
   committed state ◄── commit ◄── attacher ◄── memDAG
                                   §11          §12
                                  budget,      TTLs, size
                                  depth,       backstop
                                  conflicts,
                                  stage 3

   solicited (pulled) transactions enter at the attacher directly — §10
```

Issuance — what this node's own sequencer decides to *put on* the network — is a
separate set of gates (§13), and it is where most system-wide throttling comes
from: a sequencer that throttles itself reduces the load every other node has to
absorb.

## 4. Graceful degradation: the order things are given up

As pressure rises a node sheds in roughly this order. Each step costs something,
and the cost is stated so the sequence is auditable.

| # | Under pressure | Node gives up | Cost |
|---|----------------|---------------|------|
| 1 | Sequencer milestone builds fail or run late | **Tag-along capacity.** The AIMD controller cuts the tag-along budget from 2/3 of the cost budget to 1/3 to zero | Other people's transactions wait; the sequencer keeps its own chain moving |
| 2 | Attacher count at the cap | **Fresh sequencer gossip.** Newer sequencer transactions are dropped; older ones still pass. Branches get a small fixed headroom above the cap and are then dropped too, except a verified branch of the current or previous slot whose chain holds the branching minimum (20,000 PROX) in the LRB, which passes. Outside forward sync, attachers of milestones already past the memDAG TTL do not count | Some milestones are attached late or pulled later |
| 3 | Node is catching up | **Everything except branches** | Backlog and tippool go stale; catch-up is prioritised |
| 4 | Self-attachment latency > ~1 s, or coverage delta < 7/12 | **Branch production.** The sequencer declines to submit a branch | This node stops committing state; others still can |
| 5 | Snapshot in progress | **Unsolicited non-sequencer transactions** | Other people's transactions wait or are pulled later; sequencer transactions and branches still attach, so the node stays in step for a write as long as the state is large |
| 6 | memDAG over 50,000 vertices | **Old vertices, forcibly.** Dependency edges severed past the TTL, ignoring the active-attacher guard | Some attachers fail and their transactions must be re-attached later |
| 7 | Memory stress ≥ 80% | Nothing yet — warnings only | — |
| 8 | Memory stress = 100% | **The node.** Graceful shutdown | Downtime; recovery per §5 |

Steps 1–3 are invisible to the network. Step 4 is the first one that shows up in
consensus, and it is deliberately placed after everything cheaper: refusing to
build a branch is how a node avoids committing state it is not confident in.

## 5. Survivability and recovery

### 5.1 What recovers by itself

| Situation | Mechanism | Trigger |
|-----------|-----------|---------|
| Node falls behind | **Sync mode.** An attacher's backward walk hits the depth cap, registers that branch as a sync target, and the node enters sync mode | Automatic; `SyncTargetsPending()` |
| Node is behind by more than recursion can bridge | **Forward sync.** Pulls branches from configured `sources`, ascending, 5 in parallel, committing up to 10 per tick, until the targets are met and the set empties | Automatic when `sources` are configured |
| Node is on a fork | **Re-anchor.** Fork detection probes the source's canonical lineage in 100-slot windows, finds the common ancestor and re-roots onto the canonical lineage; the sequencer is held off until re-rooted | Automatic |
| Memory spike | Forced GC above 50% of the limit; async GC worker pinged above 60% | Automatic, once `memory.limit_mb` is set |
| memDAG leak | Size backstop force-detaches past-TTL vertices | Automatic |
| Missing or corrupt database at startup | **Snapshot restore.** `CheckAndRestoreOnStartup` finds the newest snapshot in `snapshot.directory` and restores from it | Automatic at startup |
| Transaction dropped under load | Pulled back on demand when some past cone needs it | Automatic |
| **The whole network has stopped branching** | **Bootstrap transactions** with an explicit baseline, until enough sequencers meet in one slot for coverage to consolidate past the health threshold (§5.5) | Automatic, uncoordinated |

### 5.2 What needs an operator

- **Behind by more than `sync.max_slots_behind` (8,740 slots).** Forward sync
  refuses rather than attempting a very heavy forward build; restore from a
  fresher snapshot instead.
- **Depth cap reached with no `sources` configured.** The milestone is dropped
  without being marked bad and the log says why: recursion alone cannot reach
  committed state. A node that is really that far behind fails every milestone
  the same way until `sources` are configured or a fresher snapshot is restored.
- **Memory watchdog shutdown.** The node exits; restarting it is the operator's
  call, and §5.3 applies.
- **Frozen coverage expired while the network was down.** A restarting sequencer
  can be permanently unable to build a healthy branch. This is what the two
  suppression switches exist for (§5.4).

### 5.3 Restart is a hazard, not a remedy

Restarting a sequencer under live load can fork committed state — it has
happened, and it produced an endorsement storm. The safe sequence is to let the
node drain, or to accept downtime, rather than to cycle a loaded sequencer
repeatedly. Forward sync will re-anchor a forked node (§5.1), but re-anchoring
is repair, not something to invoke on purpose.

### 5.4 Deadlock-avoidance carve-outs

Several rules are deliberately *not* enforced on the ledger, or are locally
suppressible, because strict enforcement can lock a node out permanently. They
are worth knowing as a group, because each is a place where correctness was
traded against liveness on purpose:

| Carve-out | Why |
|-----------|-----|
| **Branch health is a convention, not a ledger rule** — and relaxable over a bounded slot window (`health_relief`) | A network whose frozen coverage expired while it was down could otherwise never rebuild a healthy branch. Relaxing it is a decision the *whole network* takes together: every node must run the same window and fraction, or they disagree about which branches are reliable. A relief fraction below 1/2 would let a minority advance consensus alone, which is precisely what the threshold prevents |
| **Own sequencer milestones exempt from the attach gate** | They cannot be pulled back if dropped; the node would starve its own chain |
| **Mining transactions exempt from the unknown-sender rule** | A fresh miner's holder ID is by definition not on the ledger yet; the `mineLock` structure and its proof of work gate that path instead |
| **Branch transactions exempt from the pace check** | The final pre-branch consolidation milestone may legitimately land one tick before the branch; mirrors the ledger's own `scanInputs` exemption |
| **One unverified branch per slot while lagging** | A branch must come from the controller of its chain as this node sees it, but this node's view may be stale. While its LRB is at least 3 slots behind the clock it keeps and attaches one unverified branch per slot, which may be what it needs to catch up; it neither relays it nor takes its slot as the peers' (§7) |
| **Bootstrap sequencer exempt** from the coverage upper bound, and `ForceActivity` keeps its tag-along budget off zero | Something has to keep producing for the network to have any liveness at all |

### 5.5 Uncoordinated restart: bootstrap transactions

The hardest recovery case is not one node failing but the **whole network
stopping**. If branches stop being produced for long enough, every sequencer's
chain output ends up far in the past — and then there is nothing recent to
endorse. That is a deadlock: coverage needs endorsements, endorsements need
recent transactions, and recent transactions need someone to go first.

**Bootstrap transactions** break it. A bootstrap transaction is a non-branch
sequencer transaction with an **explicit baseline** — it names the latest
reliable branch directly instead of reaching it through endorsements — so it can
be built when there is nothing to endorse at all.

The recovery is *uncoordinated*. Nobody announces a restart time and nobody
agrees on one. Each sequencer independently notices the same thing from its own
view of the ledger and starts emitting:

| Element | Value | Why |
|---------|-------|-----|
| Stall condition | LRB more than 3 slots behind the target slot | Normal operation keeps the LRB within a slot or two, so this only trips once branches have actually stopped. It also keeps the explicit baseline in a past slot, which the ledger requires |
| Rate | At most one bootstrap transaction per sequencer per slot | It is a re-anchor, not a stream |
| Timing | Only in the first quarter of the slot | The bootstrap transaction is what *other* sequencers consolidate their coverage on, so it must leave them most of the slot to do it |
| What it extends | The sequencer's chain output **as committed in the baseline** — not its own latest milestone | Extending the milestone would chain each bootstrap transaction onto the last, growing an uncommitted cone that drifts further from the state it is meant to re-anchor to. Re-anchoring to the same committed output every slot makes them siblings instead, and the ones nobody consolidates are simply orphaned |

The stall condition is also applied on the receiving side, symmetrically
(`global.NetworkStuckAt`). A node attaches an unsolicited bootstrap transaction
only if its own LRB lags the transaction's slot by the same 3 slots — that is,
only if it sees the network as stuck too. In a branching network a bootstrap
transaction can only come from a node whose LRB is frozen: every slot it
re-spends a chain output the network committed long ago, against a baseline
nobody else is on. Attaching those is harmless once but poisonous as a stream:
each one is Good against its own baseline, keeps the sender active in the
tippool, and holds its baseline branch in its stored past cone, so the branch
is never released and everything after it stays retained in the memDAG
(observed 2026-09-23: 112k vertices on every node, one stuck sequencer). The
transaction is ignored, never invalidated — it is valid against its baseline
and another sequencer may still consolidate it, in which case the branch's past
cone pulls it in. The condition is judged again after the clock-alignment wait,
right before the transaction attaches: a sender whose clock runs ahead delivers
its transaction while every LRB is still behind its slot, so judged at reception
alone it would pass every slot (observed 2026-10-05: one external sequencer two
slots ahead, a bootstrap transaction per slot, all attached). The sequencer's
endorsement filter applies the same condition: a bootstrap transaction is an
endorsement candidate only while the node would issue one itself, since in a
branching network it adds nothing but the sender's balance and re-spends an
output a newer branch may already have spent. Lastly, a sequencer output that a
bootstrap transaction produced does not count as sequencer activity for the
delegation rating, the monitor and the chain explorer, so a sender that still
gets consolidated by someone attracts no delegations. The stuck node itself is
not helped by anything its peers do; it needs a resync from a fresh snapshot
(§5.2), or a correct clock.

The bootstrap start has a guard of its own on the sequencer side. A sequencer
is let start without waiting for sync only on a network that is stalled, not on
a node that is behind one: when the branches peers gossip run more than the
bootstrap lag past the latest branch this node holds, the node is catching up
(restored from an old snapshot, or down while the others ran on) and the
sequencer keeps waiting, with a warning, until the sync brings it level; a
bootstrap start also listens for a slot first, so the peers' branches can
arrive. Without it a bootstrap sequencer restored from the genesis snapshot
while the network was 4,400 slots on started from the genesis output and
replayed a lineage of its own that no node could reconcile (observed
2026-10-09). Start tips loaded before the wait are reloaded when the reliable
branch moved meanwhile.

Then the convergence. Each bootstrap transaction on its own carries very little
coverage. But once several sequencers have issued one **in the same slot**, they
can endorse each other — there is now something recent to endorse. Coverage
consolidates across them and grows slot by slot, and as soon as it crosses the
7/12 health threshold branches become possible again and the network takes off
under its own rules, with healthy and secure coverage behind every branch.

Nothing in that sequence is negotiated. It is the ordinary
biggest-coverage-wins behaviour, restarted from a floor that the explicit
baseline makes reachable.

Two details worth knowing. A bootstrap transaction has no endorsements and an
explicit baseline, so its past cone is nearly empty and almost the whole
attachment cost budget is free — which makes it the cheapest place in the slot
to re-freeze delegations that unfroze while the network was down, and that is
what the bootstrap proposal spends its budget on. And because the event is rare
and significant, submission is logged at warning level (`SUBMIT BOOTSTRAP TX`),
where default verbosity cannot hide it.

The health relief window (§5.4) is the fallback for the case this cannot reach:
a network whose frozen coverage expired while it was down may be unable to
assemble 7/12 at all, and then the threshold itself has to be lowered — by every
node, identically.

### 5.6 Why the network survives even when nodes do not

- **No leader means no single target.** Removing a sequencer removes one
  participant, not a turn in a schedule.
- **A shedding node still relays and still archives** (§2.4), so load shedding
  does not fragment the network's view.
- **Gossip and pull are duals.** What gossip fails to deliver, an attacher asks
  for explicitly; what a node drops, a peer can supply again.
- **Branch health stops a weakened network from pretending.** Below 7/12 of
  supply behind it, honest nodes decline to build a branch rather than commit
  state a minority chose. The network stalls visibly instead of forking quietly.
- **And a stall is recoverable without coordination.** Bootstrap transactions
  (§5.5) let sequencers re-anchor to committed state with no one to endorse,
  meet in a slot, and consolidate coverage back above the threshold on their
  own.
- **Peers with different ledger versions cannot even connect** — the libp2p
  protocol name embeds the library hash — so an upgrade mismatch is a clean
  partition rather than a stream of mutual validation failures.

---

# Part II — Gate inventory

Each gate is tagged with the layer that owns it, because that determines what
changing it costs:

| Layer | Changing it means |
|-------|-------------------|
| **ledger** | A ledger constant or EasyFL constraint. A hardfork — every node must agree, or they disagree about validity |
| **config** | A node config key. Local to the operator, no coordination |
| **const** | A hardcoded Go constant. Needs a rebuild; the same value everywhere is assumed, not enforced |
| **convention** | Not a validity rule, but a rule honest nodes follow so as not to fork. Relaxing it locally is safe only if everyone relaxes it identically |

## 6. Ingress

| Gate | What it measures | On trip | Tuned by | Layer |
|------|------------------|---------|----------|-------|
| P2P frame cap | Declared frame size | Stream read fails, message discarded | `MaxPayloadSize` = 65,531 (`peering/misc.go`) | const |
| Ledger-version match | First 8 bytes of the library hash at slot 0, embedded in the libp2p protocol names | Nodes never speak: no shared protocol ID. Since the connection itself is version-blind, the first stream that fails as "protocol not supported" bans the peer for 10 minutes: a dynamic peer is dropped, a static one is kept but closed with a warning, and its redials are closed at connect without being registered or logged | `peering/types.go`, `peering/other_ledger.go` | ledger |
| Unknown incoming peer | Peer not in `PreConfiguredPeers` that opens a gossip, pull or connectivity stream (a connection alone admits no one) | Admitted while a slot is free among the three quarters of `max_dynamic_peers` inbound peers may take (a quarter is kept for peers the node dials); otherwise one inbound peer is evicted, or, when none is eligible or the newcomer is in churn cooldown, the stream is reset and the connection kept, so the newcomer keeps its discovery DHT through us. Refused outright when autopeering is off | `peering.max_dynamic_peers` | config |
| Unregistered sender | Stream from a peer that is connected but neither registered, nor admitted by that stream, nor being dialled by us | Stream reset before the first frame is read | — | const |
| Dynamic peer count | Registered dynamic peers plus outbound autopeering dials in flight; inbound peers at most three quarters of the cap | No new peers dialled while full. An inbound newcomer is admitted by churning one existing inbound dynamic peer: at most one eviction per minute, peers inside the 2 min grace period are never victims, and outbound (autopeered) peers are protected (among inbound peers the least active goes first). Activity is parsed, signature-checked transactions plus pull requests; raw gossip frames refused at parsing do not count. A peer evicted for churn, the newcomer that caused the churn, and a peer that disconnects within 5 s of admission are barred from triggering another churn (10 minutes for the first two, 1 hour for the flapper); a peer sending 10 transactions in a minute refused for another transaction version or at the signature check is dropped and gets the 1-hour cooldown. A positive `max_dynamic_peers` below 4 is raised to 4. The connection manager high watermark (static + cap + 5) remains as a backstop | `peering.max_dynamic_peers` | config |
| Silent dynamic peer | Nothing received from a dynamic peer (gossip, pull request or connectivity record) within 1 min of being added, or for 5 min since its last message | Dropped with the 10-minute cooldown: the other side does not count us, so the link only held a slot | `firstMsgTimeout` = 1 min, `idlePeerTimeout` = 5 min | const |
| Refused outgoing stream | A stream to one peer and protocol reopened more than 3 times in 10 s, as when the peer refuses every stream | Stream paused, 1 s doubling to 30 s; messages in the pause dropped and counted (`proxima_peering_outMsgPaused`) | `maxStreamReopens`, `maxStreamPause` | const |
| Pull requests refused | — | All incoming pull requests ignored | `IgnoreAllPullRequests` | config |
| Pull from dynamic peers | Peer static or not | Pull ignored | `AcceptPullRequestsFromStaticPeersOnly` | config |
| API request body | POST body on `/api/v1/submit_tx` | Body read fails → `stage="parse"` | `maxTxUploadSize` = 2 MiB | const |
| Branch list range | `/api/v1/get_branch_list`: slots from `from_slot` to `to_branch`. The source walks back the whole range, one branch read per slot, before keeping the oldest 200 | Refused before anything is read when wider than the default forward-sync horizon | `maxBranchListSlots` = 8,740 | const |
| Stream connections | Concurrent websocket clients | Refused at capacity | `max_connections`: dagviz 5, mining stream 50 | config |
| Mining before the start slot | A mining-shaped transaction stamped before the ledger's mining start slot (`constDisableMiningUntilSlot`) | Dropped before persist and gossip, counter `mine_early_drop`, warning once per slot with the opening time; the `mineLock` refuses the same transaction at full validation | `core/core_modules/txinput_queue` | ledger |
| Copies of one mine solution | A mining transaction arriving unsolicited with the same signer, predecessor and VRF output as one already admitted in the last 32 slots: the same solution sent as several transits, one per sequencer | Dropped before persist and gossip, counter `mine_copy_drop`; checked after the signature, so a transaction reusing another miner's proof cannot crowd out the miner's own; a pulled copy always passes, and an improvement (another VRF output) is a new solution | `core/core_modules/txinput_queue` | const |
| Hash-work transits (library upgrade 6) | A mining transaction of the transaction version of library upgrade 6 or later, whose proof of work is its transaction ID (`MineWorkIsTxID`), recognised by role (one input, not a sequencer transaction, output 0 continuing the mine chain), whatever its outputs | The floor reads the ID itself, exact and free. The copy check steps aside: a solution is one transaction. A predecessor not proven here: dropped, not stored, counter `mine_unknown_pred`. Valid but not strictly better, by `MineSolutionKey`, than the best transit validated for the same predecessor and successor slot, or for a slot older than that one: dropped before persist and gossip, counter `mine_not_improvement`. A later slot is a new contest, so a best transit nobody settles holds the gate for its own slot only. Exempt from the unknown-sender rule within 8 KB and 32 outputs. A pulled transaction skips all of it | `core/core_modules/txinput_queue` | const |
| Mine proof of work at ingress | An unsolicited mining transaction: first the floor difficulty on its proof decoded but not verified (cheap, no state); then, after the signature and the copy check, full validation against the output it spends when that output is proven on this node (in the latest reliable branch state, or produced by a transit validated here at ingress or in the memDAG and newer than that branch or at most 4 slots before it, since a transit included a slot or two late is spent before the branch state holds it), which checks the proof and requires the live difficulty | Below the floor: dropped before persist and gossip, counter `mine_pow_drop`. Invalid against a proven predecessor: dropped, counter `mine_invalid_drop`. Predecessor not proven here: persisted and attached as usual but neither gossiped nor streamed to miners, counter `mine_unknown_pred`, so junk on a fabricated or long-consumed input goes no further than the node it was sent to; a milestone that needs it pulls it. A pulled transaction skips all three | `core/core_modules/txinput_queue` | ledger |
| Mining stream handshake | A client on another ledger or miner version: wrong or missing `ledger_hash` (the library hash at slot 0) or `miner_version` (the ledger's `constMinerVersion`, which the mine lock requires on every transit) on the upgrade request, typically a miner left running from a stopped network or not updated after the constant was bumped | Closed right after the upgrade with close code 1008 and the reason (the only form an old miner can display, "update proxi" for a version), never a subscriber slot; mismatching retries from the same address are answered without a log line for 5 minutes, a client with the right hash and version is always admitted (miners share an address behind NAT or a proxy); a subscriber whose version the ledger moves past is closed at its next keepalive | `api/streaming/mining_tx_server.go` | ledger |
| Stream slow consumer | Per-connection send buffer | Message dropped and counted; ping/pong deadline closes the connection | `api/streaming/` | const |

The 2 MiB API cap is far larger than any valid transaction because the body also
carries `consumed_utxos`; the transaction is still bounded by
`MaxTransactionSize` (64 KB) at parse.

## 7. Reception — `txinput_queue`

The densest cluster in the system, in this order.

| # | Gate | What it measures | On trip | Layer |
|---|------|------------------|---------|-------|
| 0 | Old sequencer gossip | Sequencer transaction from a peer, older than the memDAG ledger TTL (12 slots) by its ID, not pulled | Dropped before dedup, persist and gossip; `old_seq_drop` | const |
| 1 | Dedup (`inGate`) | Transaction ID seen before, within TTL | Dropped; `proxima_txInputQueue_repeating` bumped | const |
| 2 | Stage-1 parse | Structure, sizes, counts | Warning, dropped | ledger |
| 3 | Prefix consistency | Gossip message prefix vs the real txid | Warning, dropped | const |
| 4 | Time upper bound | Timestamp more than 6 slots past this node's ledger time, compared in ledger units before any clock conversion (`global.TooFarInFuture`) | Every source, gossip, pulled, API and txstore alike: dropped before persist, gossip and attach, `future_drop`; the dedup record is removed and the txid not marked invalid (the bound is this node's clock). Checked on the gossip message's ID before dedup and parse, again on the real txid, and in the solicit queue before its clock wait | const |
| 5 | Stage-2 validation | Canonical encoding, unsolicited transactions only (every element as the builders write it, signature data of its type's exact length; a pulled one is taken in whatever encoding exists, so the node can follow milestones that nodes of other releases accept), then signature, partial context | Dropped, `rate_control` warning; the txid is not marked invalid and the dedup record is removed, so another copy can still pass; counts toward the sending peer's invalid-transaction limit, except an encoding refusal, which an older-release peer relays in good faith | ledger |
| 4a | Old non-sequencer | Unsolicited non-sequencer transaction, from a peer or the API, older than about a day (8740 slots) | Dropped before the signature check, persist and gossip; `old_nonseq_drop` | const |
| 5a | Branch controller | Unsolicited branch, not the node's own: its signer controls the chain it claims, by the predecessor (a GOOD vertex, a milestone admitted here as that chain's, or the LRB state) or by the chain's output in the LRB, under the signer's sigLock. Then one per chain and slot | Not verified: dropped before persist, dagstores, gossip, peer credit and the peers' branch mark, `branch_unverified_drop`; the ID stays seen, so a later pull passes. While the node lags (LRB at least 3 slots behind the clock, or none), one unverified branch per clock slot is kept and attached under the cap, never relayed, pushed, credited or marked. A second verified branch of a chain in a slot: dropped, `branch_copy_drop`. A pulled branch skips the gate | const |
| 6 | Unknown sender | Holder ID has no outputs in the LRB | Dropped — **except mining transactions**, and branches, decided by gate 5a | const |
| 7 | Sender pace | Timestamp distance from this holder's recent transactions | Dropped, `rate_control` warning | ledger (pace) / config (on-off) |

**Old sequencer gossip** is refused first, on the ID that comes with the gossip
message, so it costs nothing. A milestone or branch older than the memDAG ledger
TTL (12 slots) brings no news: it is committed or orphaned, and a past cone that
still needs it pulls it, and an ID marked *pulled* passes. The limit is the
ledger TTL, not the 24-slot wall-clock TTL, because by then the pruner has
detached the milestone's past, and attaching it re-attaches the recent milestones
it builds on. Replayed unsolicited, such a
milestone used to re-attach every retained vertex of its past cone, each with its
own attacher (`kb/archive/incidents/attacher_cap_starvation.md`). Dropping it
before gossip stops a replay at the first node. A node whose clock runs more than
12 slots fast refuses all sequencer gossip here; such a node already fails the
time upper bound everywhere else.

**An old non-sequencer transaction** is refused because any past timestamp is valid and the
txstore keeps one store per day of slots: transactions stamped across the history would
make the node open a store for each of those days. One that a past cone needs is pulled,
and passes.

**Dedup** is an exact map keyed by transaction ID with a 60-slot (~10 min) TTL.
Expired entries are removed only when the map exceeds 10,000 entries, so a quiet
node remembers an ID for longer; the map is recreated every minute to release
memory, which removes nothing. Every sighting renews an entry's TTL. An entry
marked *pulled* keeps passing until a copy passes the signature check — that is
how a solicited transaction gets in after its arrival was recorded, and why a
reply with bad bytes does not use up the pass of a good one. A copy refused at
parsing, at the prefix check, at the encoding check or at the signature check removes the record of an
unsolicited ID, so the next copy is admitted.

It is an exact map rather than a bloom filter deliberately. Each entry carries
state (whether the transaction was pulled, which decides both the second pass
and whether it is gossiped), which a membership approximation cannot hold; and a
false positive would silently drop a transaction the node never saw, with no way
to notice, since unsolicited gossip is not retried. The TTL and purge threshold
keep the exact map to a few tens of thousands of entries, so it is affordable.

**Unknown sender** refuses the first transaction of a holder ID that owns
nothing in the latest reliable branch. Two exemptions, for different reasons.

*Mining transactions* bypass it because the miner's identity is new by
construction; the `mineLock` covenant's proof of work gates that path instead.
That proof is an ECVRF output under the signer's key, so checking it costs a
VRF verify, three to four times an ed25519 verify. Only a transaction spending
the single mine output pays it, behind the same dedup and signature gates as
every other transaction, and the mine chain sees one transit per few slots.
The ingress floor check on unsolicited mining-shaped transactions reads the
same value by decoding the proof without verifying it, a few microseconds and
no ledger state. It only sheds the cheapest junk: the floor is far below the
live difficulty and the decoded value can be forged without the key. What
holds a transit to the live difficulty before it is relayed is the full
validation that follows when its predecessor is proven on this node; one whose
predecessor is not is kept but not relayed.
Ahead of it, and cheaper still, the quiet start check drops a mining-shaped
transaction stamped before the ledger's mining start slot: the `mineLock`
would refuse it at full validation anyway, but by then it has been persisted
and gossiped, so a miner rushing the start would have its work relayed by every
node. The drop is logged as a warning once per slot, naming the opening time,
so the operator sees who is rushing.

*Branch transactions* are decided by the branch controller gate (5a) instead.
Partial validation reads no input, so a branch on a fabricated chain signed by
a throwaway key costs its sender nothing, and an unsolicited branch is stored,
relayed, pushed to the dagstores, taken as the peers' branch slot (which holds
back a starting sequencer that sees itself behind) and attached. So it must come
from the controller of the chain it claims. The predecessor test is the one the
pace record uses (`signersChain`); the second test, the chain's output in the
LRB under the signer's key, covers a branch arriving before its predecessor
milestone, which the LRB never holds. A key holder can still sign any number of
distinct branches of one slot, so only the first per chain and slot is admitted.

The check is against **this node's** LRB, which may be stale: right after a
controller change, or on a node that knows none of the live controllers. A
branch dropped there is pulled once a milestone needs it. A node that lags (its
LRB at least 3 slots behind the clock, the same test by which it sees the network
as stuck, or no LRB at all) keeps and attaches one unverified branch per clock
slot, since that branch may be what it needs to catch up, but does not relay it,
push it, credit its peer or take its slot as the peers'. A node catching up
normally gets verified branches from the sequencers it knows, whose past cones
bring in the new chains; one that knows none of them restarts from a newer
snapshot (§5).

**Sender pace** keeps the last 4 timestamps per holder in a ring buffer and
refuses a transaction closer than the pace to any of them. Branches are exempt;
solicited transactions skip it entirely; the check can be switched off per class
(`checkSeq`, `checkNonSeq`). The sender map is swept every 10 s against a
`360 × 127`-tick horizon and cloned every 5 minutes, so a burst of one-off
senders cannot pin memory. A mining transaction is exempt from the pace and leaves no
record: a sender on record is not looked up in the LRB again, so one would admit the other
transactions of a key the ledger does not know.

## 8. The attach gate

Passing validation does not mean the node will attach. The transaction is
already persisted and already gossiped by this point (§2.4); this gate decides
only whether to spend memDAG and attacher resources now.

Solicited transactions and this node's own sequencer milestones skip it.

| Condition | Applies to | Counter |
|-----------|-----------|---------|
| Snapshot in progress | non-sequencer, unsolicited | `tx_drop` |
| Sync targets pending, non-branch | sequencer milestones | `sync_drop` |
| Sync targets pending | non-sequencer | `sync_drop` |
| Bootstrap transaction while this node's LRB is within 3 slots of the transaction's slot | sequencer transactions | `bootstrap_drop` |
| Attacher cap reached, transaction not older than the newest attached (branches: past their fixed headroom; a verified branch of the current or previous slot whose chain holds the branching minimum in the LRB passes) | sequencer transactions | `seq_drop` |
| No local sequencer | non-sequencer | `nonseq_drop` |
| Local sequencer, transaction does not target it | non-sequencer | `nonseq_drop` |

**Anti-starvation.** At the cap, a sequencer transaction is dropped only if its
timestamp is *not older* than the latest already attached, so a backlog drains
instead of being permanently outrun by fresher gossip. Branches get a small
fixed headroom above the cap — enough to re-pull an abandoned predecessor — and
are dropped past that headroom regardless of age, so branch gossip cannot spawn
attachers without limit. A verified branch of the current or previous slot whose
chain holds the branching minimum (20,000 PROX) in the LRB passes the cap: there
is one per such chain and slot, so their number is bounded by capital, and a
burst of other branches cannot crowd it out. The check is repeated when a
future-dated transaction actually attaches, so a burst released together cannot
pass on one attacher count.

**Attachers working on the past do not hold the cap.** Outside forward sync, the
count compared with the cap leaves out attachers whose milestone was already
older than the memDAG TTL when they started (`att_past` in the stats line). That
work comes from re-attach cascades and recursive catch-up, never from this gate,
and attachers that cannot solidify used to hold the cap for a whole TTL while
every live milestone and branch was refused. They still end at the TTL
self-abort (§11), and the CPU they take is bounded by the catch-up pass cap
(§11). While forward sync is running every attacher counts, as before.

**Far-ahead gossip is deliberately not shed.** It must be allowed to attach so
its past-cone recursion reaches the depth cap and flips the node into sync mode
— the shedding rule must not disable the mechanism that detects being behind.

**A bootstrap transaction is ignored while the network is branching.** The
condition is the issuer's own stall condition applied to this node's LRB
(§5.5): a bootstrap transaction is in order only when the receiver, too, has
seen no reliable branch for 3 slots. It is dropped before any vertex exists, so
nothing is marked Bad; if some branch later commits it, its past cone pulls it
in through the bypass lane (§10).

**An access node drops all unsolicited non-sequencer transactions.** It issues
nothing and can pull anything it needs. A sequencer node keeps exactly those
targeting its own sequencer; the non-sequencer rate there is controlled by the
sequencer's attachment budget (§13), not by dropping.

## 9. Clock alignment

A transaction whose ledger time has not arrived is **deferred**, not rejected: a
goroutine sleeps until the timestamp is due, then attaches.
`proxima_general_gauge_wait` is how many are held this way. With the 6-slot
future bound (§7) this is bounded above. A transaction from outside that still
reaches the attacher before its ledger time is refused there, with a warning and
no vertex.

## 10. The bypass lane

`txsolicit_queue` is the fast track for transactions the node asked for. It has
**no dedup, no rate control, no gossip and no attach gate** — everything pushed
in is attached.

That is sound only because the *demand* side is bounded: a pull happens because
some attacher needs a specific dependency, and the depth cap, cost budget and
pull patience (§11) bound how many that can be. The bypass lane is exactly as
safe as those three.

## 11. Attachment — `core/attacher`

| Gate | What it measures | On trip | Tuned by | Layer |
|------|------------------|---------|----------|-------|
| Attachment cost budget | Past-cone cost + own inputs+outputs, a tag-along or sendWithDeadline output counting 10 from `DepositExemptOutputCostFromSlot` | `ErrAttachmentBudgetExceeded`; milestone attacher marks it **Bad** | `constAttachmentCostBudget` = 550 | ledger |
| Concurrent attachers | Live attacher goroutines, outside forward sync without those of milestones already past the memDAG TTL at start | New sequencer transactions shed at the attach gate; branches may use a small fixed headroom above the cap, and a verified branch of a chain holding the branching minimum passes | `workflow.max_concurrent_attachers`, default `max(20, 10 × GOMAXPROCS)` | config |
| Catch-up passes | Passes of reattach and revive milestone attachers running at once. A late or resumed milestone can start thousands of them, re-validating history the node already holds | The pass waits for a token, without polling; nothing is dropped or shortened. Only a running pass holds a token, so an attacher waiting for a dependency never blocks it. Between pokes a catch-up attacher polls every 100 ms instead of 10 ms | `max(2, GOMAXPROCS)`; queued: `catchup_wait` | const |
| Recursive pull depth | Branches walked backwards | Stop descending; register the branch as a forward-sync target | 50 with forward sync, 500 without | const |
| Pull patience | Pull attempts per dependency | `ErrSolidificationDeadline`; no verdict, the milestone stays restartable | 30 attempts × 2 s | config |
| Build deadline | Wall clock inside one proposal build | Build aborts and returns what it has | proposal build budget | const |
| Vertex TTL self-abort | Age of the attacher's own vertex, or of the attacher if it started later | Attacher aborts before the memDAG force-detaches its vertex; the vertex stays neither Good nor Bad, and the next attacher that needs it restarts its attachment, at most once per pull deadline per dependent | 24 slots | const |
| Baseline direction | A milestone gives a direction to its baseline: explicit baseline, same-slot sequencer predecessor, branch predecessor or endorsement; chain predecessor is an input, not a chain origin. Checked before full validation | Bad | — | const |
| Conflict detection | Double spend anywhere in the past cone | Bad | — | ledger |
| Stage-3 validation | All UTXO constraints, full context | Bad | — | ledger |
| Frozen outputs and signers | Every consumed output ID at any slot (each was unspent when the list was cut, so a back-dated spend is refused too) and, from `blocklist.ActivationSlot`, the transaction's signer, against the node's fixed list. Checked in partial-context validation, so also at `/api/v1/submit_tx` | Bad, and with it every milestone and branch that includes the transaction; the API refuses it at stage `parse`. Refused at the input gate, the ID is closed in the in-gate for its TTL, and a dependency waiting for it, or created for it later, is Bad at once instead of pulled until its solidification deadline | `ledger/blocklist` | const, consensus-relevant |
| Issuance bound | From `transaction.IssuanceBoundFromSlot`: the inflation a transaction declares, against a bound computed in Go without the EasyFL evaluator: one slot of chain inflation at the slot-0 rate on everything consumed (balance plus frozen coverage), the branch bonus ceiling on a branch, the mining reward of the slot on each mine output | Bad, and with it every milestone and branch that includes the transaction | `ledger/transaction/issuance_bound.go` | const, consensus-relevant |

The frozen-output gate is not a ledger rule: it is a validity rule a node adds
by policy. It holds for the network only while the nodes enforcing it, all with
the same list and activation slot, hold the coverage majority. A node without
the list accepts such transactions and follows the heavier side; a node with it
rejects any branch that commits one and would be left on a fork if that side
ever became the heavier.

Both attacher kinds enforce the cost budget identically during descent; only the
reaction differs. The incremental (proposal-building) attacher may *lower* its
effective budget below the ledger cap to self-throttle — the mechanism §13
drives.

## 12. memDAG

Eviction rules, not rejections. Correctness must never depend on what the cache
happens to still hold.

| Rule | Value | Layer |
|------|-------|-------|
| GC pass period | 5 s, or on request | const |
| Wall-clock vertex TTL | 24 slots | const |
| Ledger-time vertex TTL | 12 slots behind the latest committed branch, once in the memDAG more than 3 slots | const |
| Confirmed-deep pruning | 3 slots behind the LRB | const |
| Size backstop | 50,000 vertices | const |
| Branch tracking map | 20 records; cleared if the LRB is 24 slots stale | const |

The **size backstop** is a pure OOM safety valve and never trips in healthy
operation — steady state is a few thousand vertices. Over the cap, the GC
force-detaches every past-TTL vertex, severing input and endorsement edges
*regardless of the active-attacher guard*, so producers pinned by old vertices
become collectible. Consumer (`consumed`) forward edges are kept even then:
conflict detection, mutation generation and cone cleanup all depend on them.
They hold their consumers weakly, so a vertex held alive by a young one (a stuck
sequencer's bootstrap transaction re-spending an old output every slot, a late
milestone's past cone) does not keep everything after it in memory: its
consumers are reclaimed like any other detached vertex.

The ledger-time TTL exists because forward sync produces vertices that are fresh
by wall clock and ancient by ledger time. Like confirmed-deep pruning it waits
until the vertex has been in the memDAG 3 slots: a vertex old by ledger time but
attached just now (a late milestone's past cone, or the recent past a restarted
node rebuilds) is still needed by the attachers that brought it in, and detaching
it at once made them reattach it within seconds.

## 13. Issuance — the sequencer

**The tag-along budget is an AIMD congestion controller.** A `budgetLevel` in
0..6 starts at 6; each successful milestone adds 1, each failure (deadline
exceeded, no proposals) subtracts 3. The tag-along phase then builds against
`(2 × level / 6) / 3` of the ledger cost budget: a healthy sequencer uses 2/3 of
the cap, an overloaded one falls to 1/3 and then to zero tag-alongs. Slow ramp
up, sharp cut down — the same shape as TCP congestion control, for the same
reason. Delegations are inserted afterwards against the *full* budget, using
whatever the tag-along phase left.

`ForceActivity` raises the floor to 1/3 instead of zero; `DisableThrottle` pins
it at full.

| Gate | What it measures | On trip | Tuned by | Layer |
|------|------------------|---------|----------|-------|
| Tag-along budget | Milestone success/failure history | Tag-along phase gets a fraction of the cost budget | levels 0..6, +1/−3 | const |
| Max tag-along inputs | Tag-alongs per milestone | Stop inserting | `max_tag_along_inputs`, default 15 (0 = none) | config |
| Tag-along drain rate | Target tag-alongs per slot | Backlog drained no faster | `tag_along_drain_rate`, default 100 | config |
| Max frozen delegations | Delegations already frozen into a reachable epoch | Freeze refused; retried later | `max_frozen_delegations` in the sequencer data, default 300 (0 = none); the node config key of that name is ignored | sequencer data |
| Self-attachment latency | Time from submitting an own milestone to seeing it in the tippool | **Branch not submitted** | 12 ticks | const |
| Branch health | Coverage delta as a fraction of supply | **Branch not submitted** | 7/12, `constHealthyCoverage{Numerator,Denominator}` | ledger constant, convention |
| Network connectivity | Node connected at all | Branch not submitted | `sequencer.standalone` | config |
| Branch deferral | Ticks to wait for a peer branch of the same boundary | Branch delayed | `branch_deferral_ticks`, default 12 | config |
| Backlog blacklist | Output permanently unconsumable | Skipped for 5 minutes | `blacklistTTL` | const |
| Sequencer pace | Timestamp distance to the predecessor | Candidate not eligible | 3 ticks | ledger |

**Self-attachment latency** is the direct guard against the
submit-faster-than-attach spiral: if the sequencer's own last milestone has not
returned through its own pipeline within ~1 second, it stops issuing until it
does or the next slot's consolidation zone arrives.

## 14. Sync

| Gate | Value | Owner |
|------|-------|-------|
| Pull-ahead window | 5 branches pulled in parallel | `sync.pull_ahead` |
| Commit batch | 10 branches committed per tick | `sync.commit_batch` |
| Max slots behind | 8,740 — refuse, prefer a fresh snapshot | `sync.max_slots_behind` |
| Sync loop period | 1 s | const |
| Fork probe window | 100 slots, stepping back by 2 windows | const |
| Stall warning | 30 ticks without a committed branch → ERROR, repeated every 60 | const |
| Target reap | 120 ticks without a committed branch → the driven target is dropped, with a cooldown before it may be adopted again. A branch list that never delivers is not progress | const |

`pull_ahead` and `commit_batch` bound per-tick throughput and pull concurrency
only. Neither bounds how far forward sync may ultimately reach — that is
governed entirely by the attacher handoff in §11.

## 15. Node-wide

| Gate | Threshold | Action | Layer |
|------|-----------|--------|-------|
| Memory watchdog | stress ≥ 80% | Warning every 5 s | const |
| Memory watchdog | stress = 100% | **Graceful shutdown** | const |
| GC ping | stress ≥ 60% | Async GC worker pinged, min 5 s between runs | const |
| Memory pressure GC | heap > 50% of limit | Forced GC | const |
| Soft memory limit | `memory.limit_mb` | `debug.SetMemoryLimit` | config |
| GOGC | `memory.gogc`, default 50 | `debug.SetGCPercent` | config |
| Snapshot in progress | — | Unsolicited non-sequencer transactions dropped | — |
| txstore write-behind | 100 transactions, 500 ms, 1,000-entry cache | Batched DB write | const |

Memory stress is recomputed every second as `100 × Alloc / limit`, and is 0 when
`memory.limit_mb` is unset — in which case **none of the memory gates exist**.
It is reported as `memory_stress_level` in the node info API.

## 16. Ledger constraints on the path

Validity rules, identical on every node, enforced at stage-3 validation.
Changing any of them is a hardfork.

| Rule | Value | Where |
|------|-------|-------|
| Minimum storage deposit (dust) | Piecewise-linear in effective output size; **9,250,000 motes** for a plain 49-byte sigLock output (effective size 117) | `ledger/transaction/validate.go`, schedule in `storageDeposit` |
| Storage-deposit exemptions | `stem`, `tagAlong`, `sendWithDeadline` | `ledger/sdeposit.go` |
| Non-chained output carries no inflation / frozen coverage | Both are chain-only; a non-chained output must have zero of each, or a sequencer could manufacture ledger coverage with no tokens behind it | `ledger/transaction/validate.go` (per produced output, like the dust rule — a per-lock check would miss opaque locks) |
| No duplicate index-value entries | An output's slot-1 index-value tuple must not repeat a non-empty entry: the state indexer adds one trie record per entry and a duplicate makes the branch-commit mutation fail (→ GracefulShutdown). Rejecting it at validation stops the tx before it can attach anywhere | `ledger/transaction/validate.go` (per produced output; slot-1 is unevaluated data no lock polices) |
| Produced outputs | 1–256 | parse |
| Endorsements | max 8 | `constMaxNumberOfEndorsements` |
| Duplicate inputs | rejected | EasyFL |
| Transaction pace | 12 ticks; 3 for sequencer transactions | `constTransactionPace*` |
| Attachment cost budget | 550 | `constAttachmentCostBudget` |

The effective size charged by the dust rule includes the trie rows an output's
index-values entries produce, not just the UTXO bytes — the deposit pays for
permanent state, not for message size.

## 17. What is not gated

Absence of a gate is as operationally relevant as its presence.

- **Serving pull requests is unrated.** `pull_tx_server` answers every request
  it can satisfy, one goroutine per response, with no per-peer and no global
  limit. The only controls are the peering-level ones in §6, which are
  all-or-nothing.
- **`/api/v1/eval` has no request-body cap.** It reads the body with
  `io.ReadAll` and no `MaxBytesReader`, unlike `/api/v1/submit_tx`. It evaluates
  only closed formulas, but the body itself is unbounded.
- **The solicit queue has no gates at all** (§10) — by design, bounded
  indirectly.
- **Of the drop counters only `nonseq_drop` reaches Prometheus** — see below.

## Which gate is dropping my transactions

Only `att`, `wait`, `call`, `store`, `prop`, `close`, `nonseq` and `nonseq_drop`
are registered as Prometheus gauges (`proxima_general_gauge_<name>`).
**`tx_drop`, `sync_drop`, `seq_drop`, `bootstrap_drop`, `old_seq_drop` and
`att_past` are internal counters only** — visible in the periodic node stats log line (every 10 s), not in Grafana.

| Symptom | Look at | Gate |
|---------|---------|------|
| Transactions vanish, node behind | `sync_drop` in the stats line | Sync mode: only branches attach (§8) |
| A sequencer stays out of the LRB, memDAG steady | `bootstrap_drop` climbing one per slot | A stuck node is streaming bootstrap transactions; it needs a resync (§5.5, §8) |
| Non-sequencer transactions vanish during a snapshot | `tx_drop` | Snapshot load shedding (§8, §15) |
| Sequencer gossip vanishes under load | `seq_drop`; `proxima_general_gauge_att` at the cap, minus `att_past` | Attacher cap (§8, §11) |
| Old milestones arrive by gossip | `old_seq_drop` | Old sequencer gossip, someone replaying (§7) |
| Non-sequencer transactions vanish on an access node | `proxima_general_gauge_nonseq_drop` | Access node drops unsolicited non-seq (§8) |
| Sender reports rejections | `rate_control` warnings | Sender pace, or unknown sender (§7) |
| Transaction refused or Bad with `blocklist:` in the error | — | Frozen outputs and signers (§11) |
| Transaction Bad with `CheckIssuanceBound` in the error, or `[SUPPLY ALERT]` in the log | `proxima_lrb_supply_alerts_total` | Issuance bound (§11); the alert is the node noticing supply growth above the issuance allowance on the LRB |
| `proxima_general_gauge_wait` large | — | Clock alignment: transactions are early, not stuck (§9) |
| Sequencer stops taking tag-alongs | `budget: N/6` in the SLOT STATS line | AIMD budget (§13) |
| No branches produced | `WON'T SUBMIT BRANCH` warnings, with the reason | Health, self-attachment latency, or connectivity (§13) |
| memDAG growing without bound | `proxima_memDAG_numVerticesGauge` vs 50,000 | Size backstop about to force-detach (§12) |
| Node exits under load | `memory stress` in the shutdown reason | Memory watchdog (§15) |
| Every milestone rejected | `depth cap hit with forward sync disabled` | No `sources` configured (§5.2) |

`proxima_glb_attachment_cost_counter` accumulates the attachment cost of
finished sequencer attachments — the closest measure of how much work past cones
are costing.


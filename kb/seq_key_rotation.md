# Key rotation for chain accounts

> **SPEC, not built.** Draft of 2026-12-04, revised 2026-12-05, branch `feat/seq-key-rotation`. A chain account signs every transition with a new key derived from one root key, so each public key is published once, in the signature that spends the output locked to its hash, and is worthless once that spend is final. Every chain under rotation (sequencers, delegations, foundries, other chains) is indexed by the holder ID of its root key, so an owner lists them all with one query. Covers the derivation, indexing by the root (a library upgrade after upgrade 9), the node and wallet changes, how the sender of every sequencer command is authenticated, the ingate, and the rollout. Builds on the VRF key separated from the controller by library upgrade 9 (its section 3.9). Read before touching the sequencer's signing key, the controller commands, the ingate's sender rules, delegation masters or the locks of chain outputs.

## 1. Why, and what it does not do

A chain account is known by its chain ID, not by a key. The key that controls it can therefore change at every transition without changing the account. If it does, each public key appears on the ledger once, in the signature of the transaction that spends the one output locked to that key's holder ID (a hash, which reveals nothing), and stops mattering once that spend is final.

The threat is a machine that recovers an Ed25519 private key from its public key. Today a sequencer publishes its controller key with its first milestone and keeps it for the chain's whole life, so such an attacker has unlimited time to recover it and then signs a milestone of its own on the chain's latest output. With rotation the attacker must recover the key between the transaction's broadcast and its finality (section 8).

Rotation reduces exposure; it does not make Ed25519 post-quantum. A later signature type (the signature data starts with a type byte, and the holder ID hashes the type with the key) can be adopted by the same mechanism: any transition may lock its successor to a holder ID of the new type.

## 2. The derivation

### 2.1 The function

Keys are derived with **SLIP-0010 for Ed25519** (SatoshiLabs; the hierarchical derivation of BIP-32 adapted to Ed25519): deterministic, published with test vectors, and implemented by wallet libraries in Go, Rust and JavaScript and by hardware wallets, so the derivation is proven code shared with other projects rather than Proxima's own. A key is the root seed plus a path of indexes:

```
master:  I = HMAC-SHA512(key = "ed25519 seed", data = root seed)
         k = I[0:32], c = I[32:64]
child i: I = HMAC-SHA512(key = c, data = 0x00 || k || ser32(i + 2^31))
         k = I[0:32], c = I[32:64]
key:     ed25519.NewKeyFromSeed(k) at the end of the path
```

Ed25519 under SLIP-0010 has hardened children only, so every index is hardened (written i') and lies below 2^31. The root seed is the 32-byte seed of an existing Ed25519 key file, the first half of the 64-byte private key the keystore holds. The root holder ID R is the holder ID of the root key itself, `blake2b(signature type || root public key)`. The implementation is checked against the test vectors of SLIP-0010 (the formula above reproduces its ed25519 test vector 1).

### 2.2 The paths

The data of a key (a chain ID, a timestamp, an output index) is cut into indexes below 2^31:

- **chain ID:** its first 7 bytes, as c1 = bytes 0-3 read big-endian with the top bit cleared (31 bits) and c2 = bytes 4-6 (24 bits);
- **timestamp:** the 5 bytes at the head of the transaction ID, a 4-byte slot and a tick below 128, 39 bits in all (2^39 ticks of 80 ms, about 1,394 years). A path index holds 31 bits, so it is cut into the slot (31 bits, 2^31 slots of 10.24 s, about 697 years) and the tick (7 bits);
- **output index:** as it is (8 bits).

| Key | Path | Used for |
|-----|------|----------|
| output key K(o) | m / P' / 0' / c1' / c2' / slot' / tick' / idx' | locks chain output o: o is spent by K(o) |
| command key C(t) | m / P' / 1' / c1' / c2' / slot' / tick' | signs one controller command whose request transaction has timestamp t (section 6.1); c1, c2 of the sequencer's chain ID |
| landing key | m / P' / 2' / c1' / c2' | the first key of a new controller under succession (section 6.4) |

P is Proxima's purpose index, a constant fixed in the code (proposed: 5263951, "PRO" in ASCII). For K(o):

- **c1, c2** come from the chain-ID field, argument 0 of the output's chain constraint: the chain ID, or 24 zero bytes on a chain origin (so c1 = c2 = 0), where the chain ID does not exist yet (it is a hash of the origin output's ID, which covers the lock the key determines).
- **slot, tick** are the timestamp of the transaction producing o.
- **The output index** is o's index in that transaction.

The producer knows all three before it signs, since none depends on the transaction ID; a spender reads all three off the output and its ID. So the key of any output is one derivation away, with no search and no stored state: a node that restarts reads its chain output and computes the key that spends it.

**Why the timestamp, not the transition counter.** A sequencer often extends the same chain output several times in a slot, so outputs of one height appear at several ticks. Keyed by the counter they would all be locked to the same key, and spending one would publish the key of the others. Keyed by the timestamp each gets its own. Two outputs of one chain at the same tick (two transactions extending the same predecessor at the same tick, at most one of which survives) share a key; the survivor is spent by the next transition shortly after.

**Why the chain ID.** One root may control several sequencers and many other chains, and is often the operator's wallet key too. With the chain ID in the path no two chains share a key. The path takes 55 bits of it; two chains of one root share a key only if those bits are equal and they also have outputs at the same tick and index. Chain IDs are hashes, so for a root with 1,000 chains the chance of equal 55-bit prefixes is about 10^-11, before the tick and index must also coincide; chains of different roots never matter, since their paths start from different seeds. Chain origins have no chain ID; two origins of one root share a key only if created at the same tick at the same output index, which a wallet never does: it stamps its transactions at distinct ticks.

**Why the existing key can be the root.** An Ed25519 private key is a seed; the signing scalar is the clamped first half of SHA-512 of the seed. Recovering the private key from the public key yields the scalar, never the seed, which only a SHA-512 preimage would give, and SLIP-0010 starts from the seed through HMAC-SHA512. The root's public key has been published for months by every existing sequencer, and that remains harmless for the derived keys. No new key file is needed, and an operator keeps the keystore, passphrase and backups they already have. A classical theft of the key file gives everything, as today.

**Only private (hardened) derivation.** Nobody can compute a derived public key without the root seed, so the scheme publishes nothing beyond each key at its single use.

## 3. The ledger: the VRF key split of upgrade 9

Library upgrade 5 fixes the signing key of a sequencer chain except in the first slot of a 60-slot window (`_sequencerKeyFixed`, `ledger/def/upgrade5.easyfl`), because a branch's VRF proof was verified under the signer's key and the VRF message is known a slot ahead. That reason holds against rotation too: with the VRF under a rotating key, an operator could vary the key before a branch, by the tick or the number of intermediate milestones, and pick the best draw.

Library upgrade 9 removes the obstacle (`kb/library_upgrade9.md`, section 3.9):

- the VRF key is element 3 of the sequencer output's extension tuple, and `stemLock` verifies a branch's proof under it, no longer under the signer's key;
- it changes only in the first slot of a period, and only that change resets the capital fields;
- the controller, the holder of the output's `sigLock`, may change at any transition and resets nothing; the output stays a `sigLock` and the predecessor a sequencer output;
- at migration, the successor of a predecessor from before the upgrade's slot carries the signer's public key as its VRF key; a chain origin chooses its VRF key freely, and `proxi node seq init` writes the controller's public key.

Every existing chain's VRF key will therefore be its current controller key, which is the root of section 2. **The VRF key stays the root key**, not a derived one: moving to another would be a VRF key change, resetting the capital fields for a period and gaining nothing, since the root's public key is published already. A new chain does the same, so one key file still holds everything.

**The VRF key is long-lived and published.** That is acceptable. A recovered VRF key signs nothing on a rotating chain, and it cannot grind, since an ECVRF output is unique per key and message. It only lets the attacker compute that chain's draws before its branches appear (upgrade 9, section 3.9). A recovered root key does sign as R, so no output should stay locked to R itself once its owner rotates (section 10); it reveals nothing about the derived keys.

## 4. Indexing by the root holder ID

### 4.1 The problem

An output is indexed under each non-empty value of its index-value tuple (element 1; `ledger/multistate/utxo_indexing.md`), and each entry costs storage deposit. `sigLock` reads its holder from position 0 of that tuple, and `delegateLock` its master. Under rotation the holder or master changes at every transition and is never looked up by anyone: the entry costs a deposit and serves nothing. What an owner needs is the opposite, one stable value under which all its chains are listed: sequencers, delegations, foundries and any other chain it controls through rotating keys.

So a rotating chain output is indexed under R, the holder ID of its root, and the rotating holder moves out of the index-value tuple into the lock's arguments, which are not indexed. That needs a library upgrade after upgrade 9.

### 4.2 The ledger change

| Change | How | Symbols |
|--------|-----|---------|
| `rootLock(holder)`: the lock of a rotating chain output | index values `(R)`; the 32-byte holder of K(o) in the lock's argument. Unlocks by the signature of that holder only: every output has its own key, so nothing is unlocked by reference (`sigLock`'s reference arm, `unlockedByReference`, is for many outputs under one key). Produced: the argument 32 bytes, index value 0 32 bytes. | 1 new |
| a delegation's master in the lock | `delegateLock`'s one argument, today the 2-byte inflation cut, may be 43 bytes: the cut (2), the master's holder (32), then the timestamp (8) and output index (1) of the output the master produced, which the ledger does not read (4.3). Index values `(R, target)`. A 2-byte argument keeps today's meaning, the master at index value 0. | body of `delegateLock` replaced |
| a sequencer output may be `rootLock`ed | the sequencer chain's lock rule accepts `rootLock` beside `sigLock` | body of `_sequencerKeyFixed` replaced (also replaced by upgrade 9) |

R is not checked by the ledger: anyone may produce an output naming any R, as anyone may today produce a delegation naming any master. A wallet listing under R keeps only the outputs whose lock holder is a key it derives (4.3).

The delegation's target already must copy the lock and the index values byte for byte on every transition it makes (`_targetUnlockedConsumed`), so R, the master and the master's derivation data survive every target transition with no new rule. The askstop allowance check (`_decreaseWithinAllowance`) compares the request's sender with the master the wrapper passes, which now comes from the lock; it needs no change of its own.

### 4.3 Listing and recognising one's own outputs

One query, the outputs indexed under R (`GetOutputsForControllerID(R)`), returns every rotating chain output and every delegation of the owner, plus whatever others have planted under R. For each:

- **a `rootLock`ed chain output o:** derive K(o) from o's chain-ID field, timestamp and index; it is the owner's if the lock's holder is holder(K(o)). One derivation;
- **a delegation:** its current output was produced by the target, not by the master, so the master's key is that of the output the master produced, whose timestamp and index the lock carries. Derive K from them, with the chain ID and, if no match, with the zero chain-ID field (the master produced the origin); it is the owner's if the master is holder(K). At most two derivations.

This replaces the gap scans and local lists of the previous draft.

**Privacy.** Everything an owner controls through rotating keys is linked to R on the ledger, by design. Today the same holds for an owner with one key; an owner wanting unlinked holdings uses several roots.

## 5. The sequencer node

### 5.1 Signing

- `SeqTxBuilder` takes the root instead of a fixed key pair. A milestone spending chain output o signs with K(o) and locks its successor o' to `rootLock(holder(K(o')))` with index values `(R)` (today the successor copies the predecessor's lock, `txbuilder_seq.go`, `buildSequencerAndStemOutputs`). o' is the sequencer output of the milestone being built, so its timestamp and index are the builder's own. The branch VRF proof uses the root key, which element 3 names.
- Everything else a milestone consumes (tag-alongs, delegations) is unlocked through the chain, not by the signature, so nothing else changes in the builder.
- `ControllerKeys()` in `sequencer/v3/task/task.go` becomes a function of the output being spent and the one being produced.

### 5.2 Start-up

`checkSequencerStartOutput` (`sequencer/v3/sequencer.go`) accepts the start output if its lock is `rootLock(holder(K(o)))`, or the root key's own `sigLock` (a chain not yet rotated: section 9). Anything else refuses to start, as today.

### 5.3 Configuration

`sequencer.controller_key_file` keeps its name and meaning: the key file whose seed is the root. One new key, `sequencer.rotate_keys`, opt-in for good (default `false`), decides whether the next milestone locks its successor to `rootLock(holder(K(o')))` or back to the root key's `sigLock`. Either way the node can always sign the chain's current output, so switching it off and on is safe. One root may serve several sequencers, on one node or several.

## 6. Commands: who sent it

A sequencer command is a tag-along output whose sender the ledger pins to the producing transaction's signer (`sequencer/txbuilder_seq/commands.md`). A transaction has one signature, so the signer must also own the transaction's inputs. Both facts shape the scheme.

| Code | Command | Today | With rotation | Ledger change |
|------|---------|-------|---------------|---------------|
| 0 | no request | none | none | no |
| 1 | withdraw | sender = the sequencer's fixed key (node policy) | sender = holder(C(t)), t the request's timestamp (6.1) | no |
| 2 | set sequencer data | same as withdraw | same as withdraw (6.1) | no |
| 3 | ask to stop | sender = the delegation's master; the allowance checked by the ledger | sender = the master, now held in the delegation's lock (6.2) | with 4.2 |
| 4 | top up | anyone, since upgrade 7 | unchanged; sent from any key, never the master's (6.2) | no |
| future | master commands, such as a partial withdrawal from a delegation | — | as ask to stop (6.2) | as the command needs |
| 5, 6 | grant, claim (`kb/control_succession.md`, not built) | — | adapted (6.4) | no |

### 6.1 Withdraw and set sequencer data

The output keys cannot sign commands: K(o) signing a command before the milestone that spends o would publish it early. So each command gets its own key C(t), derived from the sequencer's chain ID and the timestamp t of the request transaction.

- **The check (node policy).** The sequencer accepts the command only if the sender equals holder(C(t)), computed from its own root with t the request output's timestamp. It takes at most one command per t, remembering those it has accepted within the 30-slot acceptance window. The payload needs no new field.
- **Why the timestamp.** A key recovered later cannot be reused: a forged request signed by C(t) would have to carry timestamp t, and the sequencer refuses a tag-along after 30 slots. A duplicate inside the window is refused by the memory of accepted t, which a restart loses; that leaves a window of a few minutes after a restart, far shorter than any key recovery the design assumes (section 8).
- **Funding.** C(t) owns nothing, and a transaction must spend the signer's own outputs. `proxi node seq withdraw|set` therefore picks t a few slots ahead, sends the fee plus the storage deposit to `rootLock(holder(C(t)))` indexed under R, waits until that output is in the latest reliable branch (the ingate drops transactions from senders unknown there) and t has come, and then signs the request with C(t), stamped exactly t, the change back to the wallet. If t passes before the funding settles, C(t) moves the funds on to a new C(t'). The funding output is indexed under R, so nothing strands if the wallet stops halfway. Both steps need the root, so the commands read `controller_key_file` or a wallet profile key naming it.
- **Reclaim.** If the sequencer does not take the request, the sender reclaims it in slots 30 to 389 with C(t) again, re-derived from the output's timestamp. Once C(t) is published, a key recovered in time could reclaim the fee first; the fee is small.

### 6.2 Delegation commands: the master

A delegation is a chain. Its master signs everything the owner asks of the delegation: the askstop, a future command such as a partial withdrawal from a delegation, and the master unlock that ends or re-delegates it. Today the consolidator masters every delegation with the wallet key, whose public key every wallet transaction publishes.

- **The key.** The master is holder(K(d)), with d the delegation output the master produces: the origin when it delegates, the successor when it re-delegates. The master writes the timestamp and index of d into the lock (4.2); the target's transitions leave them as they are, so the wallet re-derives the key from the current output.
- **Authentication is unchanged.** The ledger requires the sender of an askstop carrying an allowance to equal the master, and the sequencer checks the same for every askstop (`req_askstop.go`). A request signed by K(d) passes both.
- **Exposure.** The master key is published by its first use and stays relevant until the delegation is discontinued or re-delegated under a new master. A delegation the owner never commands publishes nothing. After a first use the wallet ends or re-delegates the delegation at the first slot it may: after the hold that an askstop asks for, or in the next safe revocation window.
- **Funding.** The master owns nothing but the delegation, which is frozen when an askstop is needed. As in 6.1, the wallet first sends the request's balance to `rootLock(holder(K(d)))` under R, waits until that output is in the latest reliable branch, then signs the request with K(d).
- **One exit per transaction.** A transaction has one signer, so a master-path transaction can unlock only delegations mastered by its signer. The consolidator's folds and re-delegations, which today unlock several delegations in one transaction signed by the wallet key, become one transaction per delegation.
- **Top-up** needs no authority since upgrade 7: anyone may top up any delegation. The wallet sends top-ups from any other key, never the master's, so topping up publishes nothing.
- **Future master commands** (a partial withdrawal from a delegation, or any other command only the owner may give) follow the askstop: signed by the master, checked by the sequencer and, where the ledger guarantees the effect, by the guarantor against the master.
- **Cold wallet** (`kb/cold_wallet.md`): in key mode the cold key is the root of the masters; in address mode the cold key stays off the machine, the master stays the cold holder ID in the index values (a 2-byte lock argument), and it is published only when the user first signs with it.

### 6.3 What the sequencer needs from the master

Nothing beyond the master's holder ID: it reads the master from the lock to authenticate an askstop, and acts on the delegation through its own chain. It never needs a master's key.

### 6.4 Succession (not built)

`kb/control_succession.md` moves control by granting a successor holder ID, which then claims. Under rotation the handoff milestone must lock the chain to a key the old node cannot derive. The claim request therefore carries a landing holder ID L, the holder of the new root's landing key for the chain (section 2.2), and the new root's holder ID R'; the handoff milestone locks to `rootLock(L)` under R'; the new node accepts an output locked to its landing key at start-up (5.2) and rotates from its first milestone. The grant names a command key of the successor, used once by the claim. To be settled when succession is built.

## 7. The ingate

The ingate holds each sender to a pace and drops a non-branch transaction whose signer owns nothing in the latest reliable branch (`checkSenderPace`, `isHolderKnownInLRB`, `core/core_modules/txinput_queue/txinput_queue.go`; `core/resilience.md`). Both key on the signer's holder ID, and "owns" is read from the index. With rotation:

- a milestone that extends an own milestone not yet in the latest reliable branch is signed by a holder the branch has never seen, and the sequencer pace, kept per holder ID, would never bind. **A sequencer transaction is keyed by its sequencer chain ID** for both rules: it is known if its chain ID has an output in the latest reliable branch state (one point lookup), and its pace is kept per chain ID, which is what the pace meant all along;
- a `rootLock`ed output is indexed under R, not under its holder, so **an input whose lock names the signer**, a `rootLock` argument or a delegation's master in its lock, makes the signer known, as an indexed `sigLock` input does today. The inputs are checked first already (`IsKnownController(..., inputs...)`), so this is a change in how an input's controller is read, not a new lookup.

The first change must be on every node before any sequencer rotates, so it ships in a release of its own ahead of everything else (section 9); the second ships with the library upgrade of 4.2. `core/resilience.md` is updated with both.

## 8. The exposure window

K(o) is published when the transaction spending o is broadcast. An attacker who recovers it can sign a conflicting transaction spending o and moving the chain (its balance, its identity and, for a sequencer, the delegations targeting it) to a key of its own. That transaction conflicts with the honest one, so it wins only if its side of the conflict gathers more coverage. Within a slot a sequencer's milestone is endorsed and consumed by its next milestones and folded into branches, and once it is in the past cone of the latest reliable branch nothing can replace it. The attacker must therefore recover the key in seconds, against months today.

Old keys are worthless: K(o) unlocks only o, which is spent. A key derived but not yet used has not been published.

The design assumes key recovery takes much longer than a few minutes. Under that assumption, every window in this document is safe:

| Key | Published at | Worthless after | Typical window |
|-----|-------------|-----------------|----------------|
| K(o), sequencer output | milestone broadcast | finality of that milestone | seconds |
| K(o), other chain output | transition broadcast | finality of that transition | seconds |
| C(t) | request broadcast | the sequencer's acceptance, or 30 slots | up to 5 minutes |
| delegation master K(d) | its first use (askstop or another master command) | the delegation's end or re-delegation | minutes to the next safe revocation window |
| root key, also the VRF key | already published by existing sequencers | never | signs nothing on a rotating chain |
| root seed | never | — | — |

## 9. Rollout and existing sequencers

1. **Node release, no ledger change:** the ingate keyed by sequencer chain ID (section 7). Every node upgrades before step 4.
2. **Library upgrade 9 active.** Every existing chain's VRF key becomes its current controller key, the root, with no reset (section 3).
3. **The library upgrade of section 4.2**, after upgrade 9, with a node and wallet release: `rootLock`, the delegation's master in its lock, the ingate's reading of lock controllers, the derivation, listing by R.
4. **Operators switch on `rotate_keys`.** The next milestone, signed by the root key that locks the chain today, locks its successor to `rootLock(holder(K(o')))` under R. Nothing else changes for the operator: same key file, same chain ID, same delegations, same name and data. Delegators see nothing.
5. **Wallets** create new delegations with the master in the lock and other chains with `rootLock`; existing delegations and chains keep their form until their next owner transition.

Rotation could start after step 2 with `sigLock`, before the upgrade of step 3, at the price of a useless index entry per transition and no listing by R; the chain would move to `rootLock` at its first transition after step 3. Whether that is worth offering is open (section 12).

## 10. Beyond chains

- **Plain chain accounts and foundries** use exactly the scheme of the sequencer, without the VRF: `rootLock` under R, a new key per transition. A foundry delegated to a sequencer is a delegation and follows 6.2.
- **Plain `sigLock` accounts**, the wallet's ordinary funds, publish their key at the first spend and reuse it. A wallet moving to rotation keeps its funds in a chain of its own instead, or sends each change output to a fresh `rootLock` under R; each needs its own wallet design. Until then a root that is also a wallet key keeps those funds under a published key, as today.

## 11. What changes where

| Area | Change |
|------|--------|
| Ledger | after upgrade 9 (section 3): one library upgrade with `rootLock` (one new symbol) and the bodies of `delegateLock` and `_sequencerKeyFixed` replaced (section 4.2) |
| Ingate | sequencer transactions keyed by sequencer chain ID; controllers read from `rootLock` and delegation locks (section 7) |
| `ledger` (Go) | the `rootLock` constraint; the delegate lock's master from its argument; wallet classifiers and `AddSimpleInput` accept `rootLock` |
| `ledger/txbuildercore` | SLIP-0010 for Ed25519 from a proven library (or the standard library's HMAC-SHA512) with its test vectors and the paths of section 2.2, shared by node and wallet; `rootLock` and the new delegation lock in the compose recipes |
| `sequencer/txbuilder_seq` | signing with K(o), successor under `rootLock`, VRF with the root key; commands 1 and 2 checked against C(t); askstop reads the master from the lock |
| `sequencer/v3` | start-up check (5.2), `rotate_keys` |
| `proxi node seq` | `withdraw`, `set`: two-step funding with C(t); `init`: the origin under `rootLock` when rotating; `info`: the rotating controller |
| `consolidator`, `proxi node delegate`, `proxi node summary` | masters derived per delegation, listing by R |
| Documents | `sequencer/txbuilder_seq/commands.md`, `core/resilience.md`, `ledger/multistate/utxo_indexing.md`, `kb/control_succession.md`, `kb/consolidate.md`, `kb/cold_wallet.md`; the operator page on the docs site |

`kb/dag_semantics.md` and `kb/sync_semantics.md` are untouched: no consensus value reads a key, and sync does not care who signed.

## 12. Decisions and open questions

Decided (user):

- `sequencer.rotate_keys` is opt-in for good (2026-12-04).
- The key derivation is a deterministic, well-known, platform-independent function of the root seed (2026-12-04): SLIP-0010 for Ed25519, for its proven implementations elsewhere; its data is the chain ID (first 7 bytes) and the full timestamp of the transaction, since one root controls several chains and one chain has several outputs of the same height in a slot (2026-12-05).
- Nothing about a key is kept in the index values, which are indexed (2026-12-04); rotating chains are listed by the root's holder ID instead, with an EasyFL change (2026-12-05).

Open:

1. The name `rootLock`, and whether the upgrade of 4.2 is its own or joins another.
2. Rotation with `sigLock` before that upgrade (section 9): offer it, or wait.

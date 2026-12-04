# Key rotation for sequencer chains

> **SPEC, not built.** Draft of 2026-12-04, branch `feat/seq-key-rotation`. A sequencer chain signs every milestone with a new key derived from one secret, so each public key is published once, in the signature that spends the output locked to its hash, and is worthless once that spend is final. Covers the derivation, the node and wallet changes, how the sender of every sequencer command is authenticated, the ingate, what the ledger provides (the VRF key separated from the controller by library upgrade 9, its section 3.9) and the rollout for existing sequencers. Read before touching the sequencer's signing key, the controller commands, the ingate's sender rules or delegation masters.

## 1. Why, and what it does not do

A chain account is known by its chain ID, not by a key. The key that controls it can therefore change at every transition without changing the account. If it does, each public key appears on the ledger once, in the signature of the transaction that spends the one output locked to that key's holder ID (a hash, which reveals nothing), and stops mattering once that spend is final.

The threat is a machine that recovers an Ed25519 private key from its public key. Today a sequencer publishes its controller key with its first milestone and keeps it for the chain's whole life, so such an attacker has unlimited time to recover it and then signs a milestone of its own on the chain's latest output. With rotation the attacker must recover the key between the milestone's broadcast and its finality (section 7).

Rotation reduces exposure; it does not make Ed25519 post-quantum. A later signature type (the signature data starts with a type byte, and the holder ID hashes the type with the key) can be adopted by the same mechanism: any transition may lock its successor to a holder ID of the new type.

## 2. The derivation

Every key is derived from the 32-byte seed of an existing Ed25519 key file (the first half of the 64-byte private key the keystore holds):

```
child seed = BLAKE2b-256, keyed with the root seed, of:  domain || data
child key  = ed25519.NewKeyFromSeed(child seed)
```

| Key | Domain | Data | Used for |
|-----|--------|------|----------|
| milestone key K_T | `proxima/seq/milestone` | chain ID (32) ‖ T (8, big-endian) | signs the milestone that spends the sequencer output with transition counter T |
| command key C_r | `proxima/seq/command` | chain ID (32) ‖ r (8) | signs one controller command (section 5.1) |
| delegation master M_N | `proxima/delegation/master` | chain ID (32) ‖ N (8) | masters one delegation after a re-delegation (section 5.2) |
| delegation origin master | `proxima/delegation/origin` | origin slot (4) ‖ i (1) | masters a new delegation (section 5.2) |

The VRF key is not derived: it is the root key itself (section 3).

**Why the existing key can be the root.** An Ed25519 private key is a seed; the signing scalar is the clamped first half of SHA-512 of the seed. Recovering the private key from the public key yields the scalar, never the seed, which only a SHA-512 preimage would give. The root's own public key has been published for months by every existing sequencer, and that remains harmless for the children: they are keyed by the seed. No new key file is needed, and an operator keeps the keystore, passphrase and backups they already have. A classical theft of the key file gives everything, as today.

**Why derive and not store.** The transition counter is on the chain constraint (argument 5 of `chain`, `ledger/def/chain.easyfl`), 0 at the origin and one more at every transition, checked by the ledger. A node that restarts reads the counter T off the chain output and computes K_T; it keeps no key state. Two milestones that extend the same output both sign with K_T and both lock their successor to K_{T+1}, so the sequencer's own forks never disagree about keys.

**Why the chain ID is in the data.** One root may control several chains (and is often the operator's wallet key too). With the chain ID in the data, no two chains share a key.

**Only private (hardened) derivation.** Nobody can compute a child public key without the root seed, so the scheme publishes nothing beyond each key at its single use.

## 3. The ledger: the VRF key split of upgrade 9

Library upgrade 5 fixes the signing key of a sequencer chain except in the first slot of a 60-slot window (`_sequencerKeyFixed`, `ledger/def/upgrade5.easyfl`), because a branch's VRF proof was verified under the signer's key and the VRF message is known a slot ahead. That reason holds against rotation too: with the VRF under K_T, an operator could vary T before a branch by inserting milestones and pick the count that gives the best draw.

Library upgrade 9 removes the obstacle (`kb/library_upgrade9.md`, section 3.9):

- the VRF key is element 3 of the sequencer output's extension tuple, and `stemLock` verifies a branch's proof under it, no longer under the signer's key;
- it changes only in the first slot of a period, and only that change resets the capital fields;
- the controller, the holder of the output's `sigLock`, may change at any transition and resets nothing; the output stays a `sigLock` and the predecessor a sequencer output;
- at migration, the successor of a predecessor from before the upgrade's slot carries the signer's public key as its VRF key; a chain origin chooses its VRF key freely, and `proxi node seq init` writes the controller's public key.

So after upgrade 9, rotation needs no ledger change. Every existing chain's VRF key will be its current controller key, which is the root of section 2. **The VRF key therefore stays the root key**, not a derived one: moving to another would be a VRF key change, resetting the capital fields for a period and gaining nothing, since the root's public key is published already. A new chain does the same, so one key file still holds everything.

**The VRF key is long-lived and published.** That is acceptable. A recovered VRF key signs nothing on the chain, which is locked to K_T, and it cannot grind, since an ECVRF output is unique per key and message. It only lets the attacker compute that chain's draws before its branches appear (upgrade 9, section 3.9). A recovered root key does sign as the root's holder ID, so the root should not also hold wallet funds once rotation is on (section 8); it reveals nothing about the derived keys, which are keyed by the seed.

## 4. The sequencer node

### 4.1 Signing

- `SeqTxBuilder` takes the root instead of a fixed key pair. For a milestone extending a chain output with counter T it signs with K_T and locks the successor to `sigLock(holder(K_{T+1}))` (today the successor copies the predecessor's lock, `txbuilder_seq.go`, `buildSequencerAndStemOutputs`). The branch VRF proof uses the root key, which element 3 names. Derivation is one keyed hash and one scalar multiplication; a small cache keyed by T is enough.
- Everything else a milestone consumes (tag-alongs, delegations) is unlocked through the chain, not by the signature, so nothing else changes in the builder.
- `ControllerKeys()` in `sequencer/v3/task/task.go` becomes a function of the chain predecessor being extended.

### 4.2 Start-up

`checkSequencerStartOutput` (`sequencer/v3/sequencer.go`) accepts the start output if its holder is holder(K_T) for its counter T, or the holder of the root key itself (a chain not yet rotated: section 8). Anything else refuses to start, as today.

### 4.3 Configuration

`sequencer.controller_key_file` keeps its name and meaning: the key file whose seed is the root. One new key, `sequencer.rotate_keys`, opt-in for good (default `false`), decides whether the next milestone locks its successor to K_{T+1} or back to the root key. Either way the node can always sign the chain's current output, so switching the key off and on is safe.

## 5. Commands: who sent it

A sequencer command is a tag-along output whose sender the ledger pins to the producing transaction's signer (`sequencer/txbuilder_seq/commands.md`). A transaction has one signature, so the signer must also own the transaction's inputs. Both facts shape the scheme.

| Code | Command | Today | With rotation | Ledger change |
|------|---------|-------|---------------|---------------|
| 0 | no request | none | none | no |
| 1 | withdraw | sender = the sequencer's fixed key (node policy) | sender = holder(C_r), r in the payload (5.1) | no |
| 2 | set sequencer data | same as withdraw | same as withdraw (5.1) | no |
| 3 | ask to stop | sender = the delegation's master; the allowance checked by the ledger | sender = holder(M_N), the delegation's own master (5.2) | no |
| 4 | top up | anyone, since upgrade 7 | unchanged; sent from the wallet's ordinary key, not M_N (5.2) | no |
| future | master commands, such as a partial withdrawal from a delegation | — | as ask to stop (5.2) | as the command needs |
| 5, 6 | grant, claim (`kb/control_succession.md`, not built) | — | adapted (5.3) | no |

### 5.1 Withdraw and set sequencer data

The milestone keys cannot sign commands: K_T signing a command before the milestone that spends output T would publish it early. So each command gets its own key C_r.

- **The request.** The payload carries a new field `r` (8 bytes): the slot of the request output (4 bytes, big-endian) followed by a 4-byte nonce the wallet chooses at random. The sender is holder(C_r).
- **The check (node policy).** The sequencer accepts the command only if the slot part of r equals the request output's slot and holder(C_r), computed from its own root, equals the sender. It takes at most one command per r, remembering the r values it has accepted within the 30-slot acceptance window.
- **Why the slot in r.** A key recovered later cannot be reused: a forged request with the same r would have to sit in that slot, and the sequencer refuses a tag-along after 30 slots. A duplicate inside the window is refused by the memory of accepted r values, which a restart loses; that leaves a window of a few minutes after a restart, far shorter than any key recovery the design assumes (section 7).
- **Funding.** C_r owns nothing, and a transaction must spend the signer's own outputs. `proxi node seq withdraw|set` therefore does it in two steps: a transaction from the operator's wallet sends the fee plus the storage deposit to `sigLock(holder(C_r))`; once that output is in the latest reliable branch (the ingate drops transactions from senders unknown there), a transaction signed by C_r spends it into the request, with the change back to the wallet. Both steps need the root, so the commands read `controller_key_file` or a wallet profile key naming it.
- **Reclaim.** If the sequencer does not take the request, the sender reclaims it in slots 30 to 389 with C_r again. The wallet re-derives C_r from the r on the output, so it needs no state. Once C_r is published, a key recovered in time could reclaim the fee first; the fee is small.

### 5.2 Delegation commands: the master key M_N

A delegation is a chain. Its master, the holder ID at position 0 of its index values, signs everything the owner asks of the delegation: the askstop, a future command such as a partial withdrawal from a delegation, and the master unlock that ends or re-delegates it. Today the consolidator masters every delegation with the wallet key, whose public key every wallet transaction publishes. With rotation each delegation gets a master of its own, published only when the owner first uses it:

- **The key.** M_N = KDF(wallet root, `proxima/delegation/master` ‖ chain ID ‖ N), and the master position holds holder(M_N).
- **N** is the delegation's transition counter on the output the master produces when it re-delegates (a master unlock is a chain transition, so the counter is the ledger's). The target's transitions advance the counter after that.
- **N is not stored.** Every place on a delegation that the target must preserve is either indexed (the index values) or fixed in shape (the lock, and since upgrade 7 exactly five elements), and the state is rewritten by the target. The wallet does not need it stored: the master holder ID is on the output, so it tries N from the output's current counter down until holder(M_N) matches. One derivation is a keyed hash and a scalar multiplication, about 50 µs, so even thousands of transitions take well under a second, and the wallet caches the N it finds.
- **The origin.** A new delegation has no chain ID yet: the chain ID is a hash of the origin output's ID, which covers the master in that output. Its master is therefore M = KDF(wallet root, `proxima/delegation/origin` ‖ origin slot ‖ i), with i a one-byte index the wallet gives each delegation it creates in that slot (0 for the first). The origin slot is argument 2 of the chain constraint, the same on every output of the chain, so the wallet re-derives the key by trying i from 0. Without the chain ID or this index, every delegation a wallet creates would share one master, since every origin has counter 0.
- **Authentication is unchanged.** The ledger already requires the sender of an askstop carrying an allowance to equal the stored master (`_decreaseWithinAllowance`), and the sequencer checks the same for every askstop (`req_askstop.go`). Neither needs N. A request signed by M_N passes both; one signed by anything else does not.
- **Exposure.** M_N is published by its first use and stays relevant until the delegation is discontinued or re-delegated under a new master. A delegation the owner never commands publishes nothing. After a first use the wallet ends or re-delegates the delegation at the first slot it may: after the hold that an askstop asks for, or in the next safe revocation window.
- **Funding.** M_N owns nothing, and a transaction must spend the signer's outputs: as in 5.1, the wallet first sends the request's balance to `sigLock(holder(M_N))`, waits until that output is in the latest reliable branch, then signs the request with M_N.
- **One exit per transaction.** A transaction has one signer, so a master-path transaction can unlock only delegations mastered by its signer. The consolidator's folds and re-delegations, which today unlock several delegations in one transaction signed by the wallet key, become one transaction per delegation.
- **Top-up** needs no authority since upgrade 7: anyone may top up any delegation. The wallet therefore sends top-ups from its ordinary key, never from M_N, so topping up publishes nothing about the delegation's master.
- **Future master commands** (a partial withdrawal from a delegation, or any other command only the owner may give) follow the askstop: signed by M_N, checked by the sequencer and, where the ledger guarantees the effect, by the guarantor against the stored master.
- **Finding delegations.** Today a wallet finds its delegations by its own holder ID. With derived masters it keeps a local list of its delegation chain IDs. Recovery from the key alone stays possible: list the delegations of each active sequencer (indexed by target) and keep those whose master matches a key derived as above; a few API calls per sequencer and, per delegation, a search over its counter. Slow at network scale (seconds to minutes), and needed only when the local list is lost.
- **Cold wallet** (`kb/cold_wallet.md`): in key mode the cold key is the root of the masters; in address mode the cold key stays off the machine, the master stays the cold holder ID, and it is published only when the user first signs with it.

**What it takes.** No ledger change and no change to the delegation's layout. Wallet only: `proxi node delegate`, the consolidator and `proxi node summary` derive the masters, search N and keep the list of chain IDs. Existing delegations keep their master until their next exit.

### 5.3 Succession (not built)

`kb/control_succession.md` moves control by granting a successor holder ID, which then claims. Under rotation the handoff milestone must lock the chain to a key the old node cannot derive. The claim request therefore carries a landing holder ID L, holder(KDF(new root, `proxima/seq/landing` ‖ chain ID)); the handoff milestone locks to L; the new node accepts an output locked to L at start-up (4.2) and rotates from its first milestone. The grant names a command key of the successor, used once by the claim. To be settled when succession is built.

## 6. The ingate

The ingate holds each sender to a pace and drops a non-branch transaction whose signer owns nothing in the latest reliable branch (`checkSenderPace`, `isHolderKnownInLRB`, `core/core_modules/txinput_queue/txinput_queue.go`; `core/resilience.md`). Both key on the signer's holder ID. With rotation, a milestone that extends an own milestone not yet in the latest reliable branch is signed by a holder the branch has never seen, and other nodes would drop it; and the sequencer pace, kept per holder ID, would never bind.

The fix is node policy: **a sequencer transaction is keyed by its sequencer chain ID** for both rules. It is known if its chain ID has an output in the latest reliable branch state (one point lookup), and its pace is kept per chain ID, which is what the pace meant all along. This must be on every node before any sequencer rotates, so it ships in a release of its own ahead of everything else (section 8). `core/resilience.md` is updated with it.

## 7. The exposure window

K_T is published when the milestone spending output T is broadcast. An attacker who recovers it can sign a conflicting transaction spending output T and moving the chain (its balance, its identity and the delegations targeting it) to a key of its own. That transaction conflicts with the honest milestone, so it wins only if its side of the conflict gathers more coverage. Within a slot the honest milestone is endorsed and consumed by the sequencer's next milestones and folded into branches, and once it is in the past cone of the latest reliable branch nothing can replace it. The attacker must therefore recover the key in seconds, against months today.

Old keys are worthless: K_T unlocks only output T, which is spent. A key derived but never used (K_{T+1} before the next milestone) has not been published.

The design assumes key recovery takes much longer than a few minutes. Under that assumption, every window in this document is safe:

| Key | Published at | Worthless after | Typical window |
|-----|-------------|-----------------|----------------|
| K_T | milestone broadcast | finality of that milestone | seconds |
| C_r | request broadcast | the sequencer's acceptance, or 30 slots | up to 5 minutes |
| M_N | its first use (askstop or another master command) | the delegation's end or re-delegation | minutes to the next safe revocation window |
| VRF key (the root) | already published | never | the chain's life; signs nothing on the rotated chain |
| root seed | never | — | — |

## 8. Rollout and existing sequencers

1. **Node release, no ledger change:** the ingate of section 6, and the derivation code with `rotate_keys` off. Every node upgrades before step 3.
2. **Library upgrade 9 active.** At its slot every existing chain's VRF key becomes its current controller key, the root, with no reset (section 3). Nothing for the operator to do.
3. **Operators switch on `rotate_keys`.** The next milestone, signed by the root key that locks the chain today, locks its successor to K_{T+1}. Nothing else changes for the operator: same key file, same chain ID, same delegations, same name and data. Delegators see nothing.
4. **Wallet release** for commands 1 and 2 (two-step funding, field `r`). Until it ships a rotating sequencer cannot be sent withdraw or set-data commands, so it ships with step 1 or before step 3.
5. **Per-delegation masters** in the consolidator and `proxi node delegate`: wallet only, independent of the rest, may ship at any time. Existing delegations keep their master until their next exit.

Before upgrade 9, rotation is possible only once per 60-slot window under upgrade 5, which ties the VRF to the signer and so would hand the operator a choice of draws; it is not offered.

Once a chain rotates, the root key signs nothing on it; if the operator also uses the root as the wallet key, the wallet's funds stay under a published key as today (section 9).

## 9. Beyond sequencers

- **Plain chain accounts** can use the same derivation with no ledger change: no VRF is involved, and a chain transition may already lock its successor to any holder. The wallet finds the chain by its chain ID.
- **Plain `sigLock` accounts** publish their key at the first spend and reuse it; the remedy is a new address per change output, with a derived key and the same gap scan as in 5.2. It touches every wallet command and the ingate's unknown-sender rule (each new address is unknown until funded in the latest reliable branch), so it needs its own spec.

## 10. What changes where

| Area | Change |
|------|--------|
| Ledger | nothing beyond library upgrade 9 (section 3) |
| Ingate | sequencer transactions keyed by sequencer chain ID (section 6) |
| `sequencer/txbuilder_seq` | signing with K_T, successor locked to K_{T+1}, VRF with the root key; commands 1 and 2 checked against C_r; askstop unchanged |
| `sequencer/v3` | start-up check (4.2), `rotate_keys`, key cache |
| `ledger/txbuildercore` | the derivation, shared by node and wallet; the `r` field in the request builder |
| `proxi node seq` | `withdraw`, `set`: two-step funding with C_r; `init`: as upgrade 9 builds it (the root's public key as the VRF key); `info`: shows the rotating controller and T |
| `consolidator`, `proxi node delegate`, `proxi node summary` | per-delegation masters, the search for N and the list of chain IDs |
| Documents | `sequencer/txbuilder_seq/commands.md`, `core/resilience.md`, `kb/control_succession.md`, `kb/consolidate.md`, `kb/cold_wallet.md`; the operator page on the docs site |

`kb/dag_semantics.md` and `kb/sync_semantics.md` are untouched: no consensus value reads a key, and sync does not care who signed.

## 11. Decisions

- `sequencer.rotate_keys` is opt-in for good (user, 2026-12-04).
- Delegation masters: N is not stored on the delegation, since index values are indexed; the wallet searches it (user, 2026-12-04).

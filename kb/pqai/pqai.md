# Quantum-resistant accounts: chained accounts with rotating keys

> **MASTER SPEC, draft, not built.** Started 2026-12-20, rewritten shorter 2026-12-28, branch `feat/seq-key-rotation`. An account that is a chain, controlled by a key that changes at every transition, offered as an opt-in quantum-resistant account to sequencers, delegators, wallets and foundries. Sub-specs (section 10) reference this document and hold only what is specific to them. Read before touching chain-output locks, the chain constraint's arguments, holder indexing, delegation masters, the askstop, the ingate's sender rules or the sequencer's signing key.

## 1. Why

The threat is a machine that recovers an Ed25519 private key from its public key. Every signature publishes the public key. An account that keeps one key for life gives such an attacker unlimited time.

A **chained account** is known by its chain ID, not by a key, so its key can change at every transition. Each output is locked to the holder ID (a hash) of a key not yet published. The key is published once, by the transaction that spends the output, and is worthless when that transaction is final.

What it does not do:

- It does not make Ed25519 post-quantum; it shortens the exposure of each key. A post-quantum signature type can be adopted later by the same mechanism, since the holder ID covers the signature type.
- It does not protect accounts that do not opt in.
- It does not protect the branch VRF (8.1).

### 1.1 Exposure and withholding

| Key | Published by | Worthless after |
|---------------|--------------|-----------------|
| key of a chain output | the transition that spends it | finality, normally seconds |
| master key of a delegation | the owner's own unlock, never a request (6) | finality, normally seconds |
| stop key of a delegation | the askstop | it never controls the balance (6.3) |
| root key | already published by most accounts | it controls nothing on a rotating account |
| root seed | never | — |

An attacker who breaks a key before finality can sign a conflicting transaction and compete with the honest one. The design assumes that breaking a key takes much longer than a few minutes. That is enough only if nobody can delay the transaction, so two rules bind the whole design:

1. **A key is published only by a transaction whose finality does not depend on one party.** The sequencer that receives the tag-along fee may ignore a wallet's transaction. If it is not final within a few slots, the wallet extends it with another transaction that pays a different sequencer, which brings in both.
2. **A request that only one party can carry out is never authorised by a key that controls funds.** That party can hold the request back until the key is broken.

## 2. The scheme

1. The owner holds one **root key**, an ordinary Ed25519 key file. **R** is its holder ID.
2. Each chain output o is locked to the holder ID of a key **K(o)**, derived from the root seed and data on the output (3).
3. The transition spending o is signed by K(o) and locks the successor to the next key.
4. Tokens are sent to the chain ID, not to a key.

The chain constraint knows nothing about locks, so rotation is a convention about the locks of chain outputs. The ledger supports it with a key field on the chain output (4), indexing under R (5), and two one-time keys in a delegation (6).

## 3. Key derivation

**SLIP-0010 for Ed25519**, a published standard with test vectors and existing implementations:

```
master:  I = HMAC-SHA512(key = "ed25519 seed", data = root seed)
         k = I[0:32], c = I[32:64]
child i: I = HMAC-SHA512(key = c, data = 0x00 || k || ser32(i + 2^31))
         k = I[0:32], c = I[32:64]
key:     ed25519.NewKeyFromSeed(k) at the end of the path
```

All indexes are hardened (written i') and below 2^31. The root seed is the 32-byte seed of an existing key file, the first half of the 64-byte private key.

| Derived value | Path | Use |
|---------------|------|-----|
| output key K(o) | m / P' / 0' / c1' / c2' / slot' / tick' / idx' | locks chain output o; also a delegation's master key |
| command key | m / P' / 1' / c1' / c2' / slot' / tick' | signs one command to one's own sequencer, sent at that slot and tick (8.1) |
| landing key | m / P' / 2' / c1' / c2' | first key of a new root under succession (`kb/control_succession.md`, not built) |
| stop key | m / P' / 3' / c1' / c2' / slot' / tick' / idx' | signs a delegation's askstop (6.2) |

- **P** is a constant (proposed 5263951, "PRO").
- **c1, c2** are the first 7 bytes of the chain ID: bytes 0-3 with the top bit cleared, and bytes 4-6. On a chain origin the chain ID does not exist yet, so both are 0.
- **slot, tick, idx** are the timestamp of the transaction producing the output and the output's index in it.

The owner derives the key of any output from the output itself, with no stored state.

**Why the timestamp and not the chain height:** a sequencer extends one output several times in a slot, so outputs of the same height would share a key. **Why the chain ID:** one root controls many chains; without it, outputs of two chains at the same tick would share a key. **Why an existing key can be the root:** breaking a public key yields the signing scalar, never the seed, and all derivation starts from the seed. Theft of the key file gives everything, as today.

**On a delegation** the current output is produced by the target, so its timestamp says nothing. The key field stores the timestamp and index of the output the owner produced (4). The reader tries the chain ID, then zeros (the owner produced the origin): at most two derivations.

**Warnings to users.** Never use a derived key, or the root key, to lock another account's output. Funds left under the root's own `sigLock` stay exposed. Two machines must not move the same account from one root.

## 4. The key field in the chain constraint

An owner can recognise its key by trying, but on a delegation the key's timestamp must be stored somewhere, and a visible flag lets every tool derive keys the same way for all chains.

`chain()` has seven arguments, all constrained. The last one, `$6`, is the **branch counter**, the number of branches the chain has produced (there is no other "branch height"). It is information only:

- **EasyFL:** checked by `_validBranchCounter` and, on an origin, by `_validChainProduced`. Nothing else reads it.
- **Go:** no consensus code and no node policy reads it. Transaction builders fill it in; the API, the explorer and `proxi` display it.

It is replaced by the **key field**, with no new symbol:

| `$6` | Meaning |
|------|---------|
| empty | fixed key, as today |
| `0x01` | rotating; the key is derived from the output's own timestamp and index |
| `0x02` ‖ t (5 bytes) ‖ i (1 byte) | rotating; the key is derived from the stored timestamp and index (delegations) |

A tuple with free elements was considered and rejected: a field no rule interprets can be filled by anyone who may move the chain.

**Who may change it.** `chain()` checks only the form. A lock that lets somebody other than the owner move the chain must keep `$6` unchanged. There are two: `mineLock`, which today leaves the chain constraint to `chain()` and so needs one more check, and the target's path of `delegateLock`. This is the general rule that a lock others can spend pins its successor in full (`ARCHITECTURE.md`).

Old outputs carry a branch count in `$6`. Only produced outputs are checked, so the first transition after the upgrade replaces it, and tools ignore the field on older outputs. **`mineLock` and `delegateLock` must pin the new value on that first transition too:** a predecessor from before the upgrade counts as empty.

## 5. Indexing and locks

An output is indexed under every value in its index-value tuple. `sigLock` keeps its holder there. With rotation that value changes every time, so nobody can look it up. Therefore **the index holds R, and the current holder moves into the lock's argument**, which is not indexed.

| Lock | Rotating form | Symbols |
|------|---------------|---------|
| `sigLock` on a chain output | `sigLockRotating(holder)`, index `(R)`; unlocked only by the holder's signature | 1 new |
| `delegateLock` | holders of the master key and the stop key in the argument, index `(R, target)` (6.1) | body replaced |
| sequencer output | `_sequencerKeyFixed` accepts `sigLockRotating` | body replaced |
| `tagAlong` sent by a rotating account | `tagAlongRotating(reclaim holder)`, index `(R, target)` | 1 new, optional |

**R proves nothing.** Anyone can produce an output naming any R, as anyone can do with a holder ID today. The wallet asks for everything under R and keeps only outputs whose holder is a key it derives. Everything a root controls is visibly linked on the ledger; unlinked holdings need several roots.

**Why a rotating tag-along.** Today the signer of a tag-along may reclaim it in slots 30 to 389. If a rotating account sends one, its published key can reclaim it, so a target can ignore the tag-along, break the key and take the tokens. Only that amount is at risk. The rotating form names a reclaim holder whose key is unpublished. It matters for large top-ups, not for fees.

**The ingate** (`core/resilience.md`) paces each signer and drops transactions of signers that own nothing in the latest reliable branch. Two changes:

- a sequencer transaction is identified by its sequencer chain ID instead of its signer. This needs a node release of its own, on every node before anyone rotates;
- a signer named in the argument of a consumed output's lock counts as known.

## 6. Delegations

**Scope: the way delegations work does not change.** Freezing, the advance, the askstop with its allowance, cap and window, top-ups, putting on hold and unlocking keep today's rules. Only the keys change: one-time keys instead of one permanent key, and where they are stored.

A delegation is moved by its target sequencer, and only the target can carry out a request about it. The design must hold when the target is malicious and can break published keys.

### 6.1 Two one-time keys

Today one key, the master's, does two things: it signs the askstop and it unlocks the delegation. If it signs an askstop, a malicious target can hold the request back, break the key, put the delegation on hold itself and unlock the whole balance. So the two uses get two keys:

| Key | Signs | If broken |
|-----|-------|-----------|
| **stop key** | the askstop | limited damage (6.3) |
| **master key** | only the unlock, when the delegation is not frozen: take the balance or delegate again | the whole balance |

`delegateLock`'s argument becomes the cut (2 bytes), the master key's holder ID (32) and the stop key's holder ID (32). A 2-byte argument keeps today's form and rules. The key field is `0x02 ‖ t ‖ i`, from which the owner derives both keys (3). The owner writes all of this when it delegates; the target must copy it unchanged, as it copies the lock today.

### 6.2 The askstop

As today:

- The target may put a frozen delegation on hold at any time. If it does so on its own, it loses the rest of the advance and its own cut of the inflation.
- It gets the unearned part of the advance back only if the owner authorised it: an askstop names the allowance, the most the target may take, and the ledger checks its sender. The allowance is bounded by the cap and expires 30 slots after the request.
- A delegation on hold can be moved only by the owner.

The one change: the ledger and the sequencer compare the sender with the **stop key's holder ID** instead of the master's.

**Funding.** The stop key owns nothing, and a transaction must spend an output of its signer. The wallet first sends the fee and the storage deposit to the stop key's holder ID (`sigLockRotating`, index R), waits until that output is in the latest reliable branch, and then sends the askstop signed by the stop key. If the target ignores the request, the owner may send another, signed by the same stop key.

### 6.3 Worst cases

The largest advance is a full freeze (60 epochs, about 4.3 days) at a 100% share: about **0.12% of the delegated amount** at the current inflation, 1,165 PROX on 1,000,000.

| Attacker | What it can do | Owner's loss |
|----------|----------------|--------------|
| malicious target, no askstop sent | put the delegation on hold, as today | future yield until the owner acts, about 0.03% a day; keeps the whole advance |
| target that holds back an askstop and breaks the stop key | sign an askstop of its own, at a time of its choice, with the largest allowance the cap permits | the same future yield, and **at most one advance** |
| anybody else who breaks the stop key | send such an askstop to an honest target | the same; the attacker gains nothing |
| anybody who breaks the master key before the unlock is final | take the delegation | **the whole balance** (6.4) |

- The stop key is published only when the owner asks for a stop. A delegation never asked to stop exposes nothing.
- The damage does not repeat: a stopped delegation cannot be frozen again until the owner delegates anew, with new keys.
- The loss can reach a whole advance because the cap is measured from the start of the freeze, not from the stop. With an honest key this does not matter, since the owner signs the exact amount. The cap stays as it is.

**Rejected:** authorising the askstop by R. R is usually public already, so a target able to break it could authorise its own stops without the owner ever asking.

### 6.4 Unlocking without a stop

This is the one case that puts the balance at risk. After a freeze runs out, the target may not freeze again for 60 slots, about 10 minutes, and the owner can unlock directly. If the unlock does not become final in that window, the target can freeze again while the master key is already published, and has a whole freeze to break it. Rules for the wallet:

- send the unlock at the start of the window, never near its end, and follow up through other sequencers (1.1);
- prefer to stop first: a delegation on hold has no deadline.

### 6.5 Not in this design: withdrawing from a frozen delegation

There will be **no ledger rule for withdrawing part of a frozen delegation**. It would have to enforce the amount and the destination, which makes the covenant too complicated and prone to bugs. Instead a wallet command, `askwithdraw`, will do it in several transactions: askstop, then delegate again with less. It has its own independent spec and needs nothing from this one.

Top-ups need no authority since upgrade 7 and do not change.

### 6.6 Wallet side

- The consolidator and `proxi node delegate` derive a master key and a stop key for each delegation, and list delegations under R.
- A transaction has one signer, so unlocking several delegations takes one transaction for each.
- **Cold wallet** (`kb/cold_wallet.md`): the master key comes from the cold root or is the cold holder ID. The stop key can come from the hot root, since it cannot touch the balance, so the hot machine can stop delegations by itself.

## 7. Turning rotation on and off

Rotation is opt-in for each account. **On:** the owner's next transition sets the key field and uses the rotating lock. **Off:** the reverse, back under the root key.

The ledger cannot tell whether the keys really change, so a rule making rotation irreversible would protect nothing. Recommended: the node and `proxi` refuse to turn it off unless forced, with a warning that the published root key would control the account again.

## 8. Applications

### 8.1 Sequencers

The sub-spec must meet the following:

- **Switching on:** at `proxi node seq init` or later, by a node config key or by sequencer data set with `set-params`. Open.
- **Milestones** carry key field `0x01` and `sigLockRotating` under R.
- **The VRF key stays the root key and is not rotated** (decided 2026-12-20). Every change of it resets the capital fields of upgrade 9, so a chain changing it every period would never be eligible for a branch. A broken VRF key only reveals the chain's future draws. The node must stop moving the VRF key to the signer's key.
- **Commands to one's own sequencer** (withdraw, set data) keep today's rules; only the key they are signed with changes. This is the simple case: wallet and node share the root, so the node can recompute any derived key. Each command is signed by its own one-time command key, derived from the command's timestamp, and the node compares the sender with that key's holder ID instead of its fixed controller key. It accepts each timestamp once, within today's 30-slot window, so a key broken later is useless. The command key is funded first, like a stop key (6.2). No ledger change.
- **Succession:** the handoff locks the chain to the new root's landing key.

### 8.2 Wallets: the chained account

A separate spec. The wallet keeps its funds in one chain of its own instead of `sigLock` outputs:

- **Receiving:** senders use `chainLock` to the chain ID. A tag-along also works, but its sender can take it back from slot 30 and anybody from slot 390, so the wallet counts it only once collected.
- **Spending and collecting:** transitions of the chain; `compact` folds incoming outputs into its balance.
- **Configuration:** a section in the wallet profile and its own set of commands. Rotation is opt-in; even without it the account does not depend on a particular key.

### 8.3 Foundries and other chains

The generic scheme, with nothing added. A delegated foundry follows section 6.

## 9. Implementation

| Step | Kind | Content |
|------|------|---------|
| 0 | node release | the ingate identifies sequencer transactions by chain ID (5) |
| 1 | library upgrade, node and wallet release | the key field, `sigLockRotating`, the derivation, listing under R; sequencers and foundries |
| 2 | library upgrade, possibly with step 1 | delegations: the two one-time keys; `tagAlongRotating` if chosen |
| 3 | wallet release | the chained wallet account |

`askwithdraw` is independent of all steps.

**Migration.** Nothing moves on its own. A sequencer that switches on keeps its key file, chain ID, delegations and data. Existing delegations keep today's form and rules until the owner delegates again.

**Ledger symbols.** New: `sigLockRotating`, and `tagAlongRotating` if chosen. Bodies replaced: `_validBranchCounter`, `_validChainProduced`, `_mineSuccessorState`, `_sequencerKeyFixed`, `delegateLock` and its target path. `ensureStopDelegation` does not change.

**Outside the ledger:** the parsers and builders of the chain constraint and the locks (`ledger`, `ledger/txbuildercore`), the displays that show the branch counter (API, explorer, `proxi`), `sequencer/txbuilder_seq`, the consolidator, and the documents `core/resilience.md`, `ledger/multistate/utxo_indexing.md`, `sequencer/txbuilder_seq/commands.md`, `kb/consolidate.md`, `kb/cold_wallet.md`, `kb/control_succession.md`.

`kb/dag_semantics.md` and `kb/sync_semantics.md` are not affected: no consensus value reads a key or the key field.

## 10. Sub-specs

| Topic | Document | State |
|-------|----------|-------|
| sequencers | `kb/pqai/seq_key_rotation.md` | old draft; to be rewritten from scratch once this document is approved |
| the chained wallet account | — | not written |
| `askwithdraw` | — | not written; independent of this design |

Delegations and foundries are covered here.

## 11. Decisions and open questions

Decided (user):

- Rotation is opt-in (2026-12-04).
- SLIP-0010 from the existing key file's seed; the key's data is the chain ID and the timestamp (2026-12-05).
- Rotating accounts are listed under the root's holder ID (2026-12-05).
- The VRF key stays the root key (2026-12-20).
- A request that only its receiver can carry out is not authorised by a key that controls funds (2026-12-27).
- No ledger support for withdrawing from a frozen delegation; `askwithdraw` is a wallet command with its own spec (2026-12-28).
- The handling of delegations and requests does not change; only the keys do. In particular the target is compensated for an early stop only if the owner authorised it (2026-12-28).

Open:

1. The key field in place of the branch counter, and its format (4).
2. A separate stop key for the askstop, and its limited worst case (6.1, 6.3).
3. `tagAlongRotating`: a new symbol, or accept the risk to large top-ups (5).
4. Turning rotation off: node and wallet policy (recommended) or a ledger rule (7).
5. Switching a sequencer on: node config or sequencer data (8.1).
6. Steps 1 and 2 in one library upgrade or two (9).
7. The name: `sigLockRotating` or `rootLock`.

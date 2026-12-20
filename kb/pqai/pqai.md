# Quantum-resistant accounts: chained accounts with rotating keys

> **SPEC, draft, not built.** Started 2026-12-20 on `feat/seq-key-rotation`. The general approach: an account that is a chain, controlled by a key that changes at every transition, offered to every holder as an opt-in quantum-resistant account. The general part covers the scheme, the key derivation, a rotation field in the chain constraint, indexing under a stable root holder ID and chains moved by others. Later chapters apply it to sequencers, delegations, wallets and foundries, and an implementation plan in several releases follows. It takes in `kb/pqai/seq_key_rotation.md` (key rotation for sequencers, draft of 2026-12-05), which stays the detailed sequencer sub-spec; where the two differ, this document is newer and the difference is listed in section 12. Read before touching chain-output locks, the chain constraint's arguments, holder indexing, delegation masters or the sequencer's signing key.

## 1. Why

The threat is a machine that recovers an Ed25519 private key from its public key. Every key that has signed a transaction has published its public key. Today an account keeps one key for life, so an attacker has unlimited time to recover it and then spends everything still locked to it.

A **chained account** is known by its chain ID, not by a key. Its controlling key can therefore change at every transition without changing the account. If it does, each public key is published once, in the signature that spends the one output locked to its holder ID (a hash, which reveals nothing), and stops mattering once that spend is final. The attacker must recover the key between broadcast and finality, seconds instead of months (`seq_key_rotation.md`, section 8).

What this does not do:

- It does not make Ed25519 post-quantum. It shrinks the exposure of each key to one transition. A post-quantum signature type can later be adopted by the same mechanism: the signature data starts with a type byte, the holder ID hashes the type with the key, and any transition may lock its successor to a holder ID of the new type.
- It does not protect accounts that do not opt in. A plain `sigLock` account keeps its key, as today.
- It does not protect the branch VRF, which is elliptic-curve too and whose key stays the long-lived root key (section 8.1).

## 2. The generic scheme

A chained account under rotation is a chain whose every output is locked to its own key:

1. The owner holds one **root key**, an ordinary Ed25519 key file. Its seed never leaves the owner.
2. Each chain output o is locked to the holder ID of a key **K(o)** derived from the root seed and from data the output itself carries (section 3).
3. The transition that spends o is signed by K(o) and locks the successor o' to the holder ID of K(o'), a key not yet published.
4. Funds sent to the account are addressed to its chain ID (`chainLock`, tag-alongs), not to a key, so the sender needs no knowledge of the key and nothing in the account depends on it.

The chain constraint does not care about the lock: it guarantees the account's identity (the chain ID), its history and its inflation, and the lock decides who may move it. Key rotation is therefore a convention about locks on chain outputs, not a property of chains. The ledger needs four things for the convention to work well, and this document designs each in a generic way:

| Need | Why | Section |
|------|-----|---------|
| a deterministic key derivation | the owner (a node after restart, a wallet on another machine) computes the key of any output with no stored state | 3 |
| a rotation field on the chain output | says whether the account rotates, and carries the key index where the output's own data cannot | 4 |
| indexing under a stable ID | the holder ID changes at every transition; the owner must still list all its accounts with one query | 5 |
| key changes for chains others may move | a delegation is moved by its target sequencer, which must not be able to choose or change the owner's key | 6 |

## 3. Key derivation

The derivation is a deterministic, well-known, platform-independent function of the root seed (decided 2026-12-04), its data the chain ID and the timestamp of the transaction (decided 2026-12-05). It was first written for sequencers in `seq_key_rotation.md` and applies unchanged to every chained account.

### 3.1 The function

Keys are derived with **SLIP-0010 for Ed25519** (SatoshiLabs; the hierarchical derivation of BIP-32 adapted to Ed25519): deterministic, published with test vectors, and implemented by wallet libraries in Go, Rust and JavaScript and by hardware wallets, so the derivation is proven code shared with other projects rather than Proxima's own. A key is the root seed plus a path of indexes:

```
master:  I = HMAC-SHA512(key = "ed25519 seed", data = root seed)
         k = I[0:32], c = I[32:64]
child i: I = HMAC-SHA512(key = c, data = 0x00 || k || ser32(i + 2^31))
         k = I[0:32], c = I[32:64]
key:     ed25519.NewKeyFromSeed(k) at the end of the path
```

Ed25519 under SLIP-0010 has hardened children only, so every index is hardened (written i') and lies below 2^31. The root seed is the 32-byte seed of an existing Ed25519 key file, the first half of the 64-byte private key the keystore holds. The root holder ID R is the holder ID of the root key itself, `blake2b(signature type || root public key)`. The implementation is checked against the test vectors of SLIP-0010 (the formula above reproduces its ed25519 test vector 1).

### 3.2 The paths

The data of a key (a chain ID, a timestamp, an output index) is cut into indexes below 2^31:

- **chain ID:** its first 7 bytes, as c1 = bytes 0-3 read big-endian with the top bit cleared (31 bits) and c2 = bytes 4-6 (24 bits);
- **timestamp:** the 5 bytes at the head of the transaction ID, a 4-byte slot and a tick below 128, 39 bits in all (2^39 ticks of 80 ms, about 1,394 years). A path index holds 31 bits, so it is cut into the slot (31 bits, 2^31 slots of 10.24 s, about 697 years) and the tick (7 bits);
- **output index:** as it is (8 bits).

| Key | Path | Used for |
|-----|------|----------|
| output key K(o) | m / P' / 0' / c1' / c2' / slot' / tick' / idx' | locks chain output o: o is spent by K(o) |
| command key C(t) | m / P' / 1' / c1' / c2' / slot' / tick' | signs one controller command whose request transaction has timestamp t (`seq_key_rotation.md`, section 6.1); c1, c2 of the sequencer's chain ID |
| landing key | m / P' / 2' / c1' / c2' | the first key of a new controller under succession (`seq_key_rotation.md`, section 6.4) |

P is Proxima's purpose index, a constant fixed in the code (proposed: 5263951, "PRO" in ASCII). For K(o):

- **c1, c2** come from the chain-ID field, argument 0 of the output's chain constraint: the chain ID, or 24 zero bytes on a chain origin (so c1 = c2 = 0), where the chain ID does not exist yet (it is a hash of the origin output's ID, which covers the lock the key determines).
- **slot, tick** are the timestamp of the transaction producing o.
- **The output index** is o's index in that transaction.

The producer knows all three before it signs, since none depends on the transaction ID; a spender reads all three off the output and its ID. So the key of any output is one derivation away, with no search and no stored state: a node that restarts reads its chain output and computes the key that spends it.

**Why the timestamp, not the transition counter.** A sequencer often extends the same chain output several times in a slot, so outputs of one height appear at several ticks. Keyed by the counter they would all be locked to the same key, and spending one would publish the key of the others. Keyed by the timestamp each gets its own. Two outputs of one chain at the same tick (two transactions extending the same predecessor at the same tick, at most one of which survives) share a key; the survivor is spent by the next transition shortly after.

**Why the chain ID.** One root may control several sequencers and many other chains, and is often the operator's wallet key too. With the chain ID in the path no two chains share a key. The path takes 55 bits of it; two chains of one root share a key only if those bits are equal and they also have outputs at the same tick and index. Chain IDs are hashes, so for a root with 1,000 chains the chance of equal 55-bit prefixes is about 10^-11, before the tick and index must also coincide; chains of different roots never matter, since their paths start from different seeds. Chain origins have no chain ID; two origins of one root share a key only if created at the same tick at the same output index, which a wallet never does: it stamps its transactions at distinct ticks.

**Why the existing key can be the root.** An Ed25519 private key is a seed; the signing scalar is the clamped first half of SHA-512 of the seed. Recovering the private key from the public key yields the scalar, never the seed, which only a SHA-512 preimage would give, and SLIP-0010 starts from the seed through HMAC-SHA512. The root's public key has been published for months by every existing sequencer, and that remains harmless for the derived keys. No new key file is needed, and an operator keeps the keystore, passphrase and backups they already have. A classical theft of the key file gives everything, as today.

**A stored key index.** On a chain others move (section 6) the current output was not produced by the owner, so its own timestamp and index say nothing about the owner's key. The key field then stores the timestamp t and output index i of the output the owner produced to set the key (the chain origin, or an owner command request), and the key is derived with them in place of the output's own. The chain-ID part is the chain ID, or zeros when that output was the chain origin; a reader that cannot tell tries the chain ID first, then zeros: at most two derivations, and a holder comparison decides.

**Only private (hardened) derivation.** Nobody can compute a derived public key without the root seed, so the scheme publishes nothing beyond each key at its single use.

### 3.3 Warnings

The wallet and the node must warn about:

- **Reusing a key across accounts.** A key derived for one chain and used to lock an output of another, or the root key used to lock a rotating chain's output, makes one publication expose both. The wallet never does it, and `proxi` refuses a lock it did not derive for that output.
- **The root as an everyday key.** The root may also be the wallet's ordinary `sigLock` key, and then its public key is published at its first spend. That is harmless for the derived keys, but funds left under the root's own `sigLock` stay exposed. A wallet that opts in moves them into a chained account (section 8.3).
- **Copying a root to another machine.** Two nodes rotating the same chain from one root would sign conflicting transitions; the same as running one sequencer twice today.

## 4. The rotation field

### 4.1 What the field is for

On the ledger, nothing in a chain output says whether its key rotates. The owner does not strictly need it: it can test both candidates, its root holder ID and the holder of K(o), against the lock, at the cost of one derivation and two hashes. The field is still worth carrying for three reasons:

1. **Chains moved by others** (section 6): a delegation's output is produced by its target sequencer, so its own timestamp says nothing about the master's key. The key index must be written on the output by the owner and kept by everyone else.
2. **One generic derivation for every chain**: a wallet or explorer derives the key of any chain output from the output alone (chain ID, timestamp or stored key index, rotation flag), without knowing the lock's semantics.
3. **A visible, declared policy**: explorers and wallets show which accounts rotate, and the reference software can refuse to turn rotation off (section 7).

### 4.2 Where it can go: the branch counter

`chain()` has fixed arity 7 (`ledger/def/chain.easyfl`), every argument constrained by value, so there is no free byte. Adding an argument changes the arity, which needs a new symbol. Its last argument, `$6`, is the **branch counter**: the number of branches the chain has produced (there is no "branch height" field; `$5` is the transition counter, the chain height).

- **EasyFL.** `_validBranchCounter` requires `$6` to be the predecessor's plus 1 on the sequencer output of a branch and the predecessor's otherwise; `_validChainProduced` requires it empty at origin. No other EasyFL function reads it: no lock, no ensure constraint, no upgrade. `chain()` and these helpers are still the genesis versions.
- **Go, consensus.** Nothing in `core/` (attacher, vertex, memdag, branches, coverage, ingate), `ledger/multistate`, `ledger/transaction` or `sequencer/v3`'s decisions reads it.
- **Go, policy.** Nothing.
- **Go, builders.** The sequencer's builder adds 1 on a branch (`sequencer/txbuilder_seq/txbuilder_seq.go`); every other builder copies it (delegations, foundries, `utxodb` recipes, examples). `ledger/chain.go` rejects a branch counter above the transition counter, a Go check only.
- **Go, display.** The API (`api/api.go`, `api/chain_explorer`, `api/server`), the client and `proxi` (`seq_cmd/info.go`, `allchains.go`, `delegate/target_info.go`) show it.

The chain height (`$5`) is no candidate: the miner uses it as its tree height, the sequencer rating counts transits by it, and the miner checks it.

**Conclusion:** the branch counter is information only. Its loss costs a number on the explorer, recoverable by counting a sequencer's branches in the DAG store. Repurposing `$6` needs no new symbol: the bodies of `_validBranchCounter` and `_validChainProduced` are replaced, keeping their arity. It is a library upgrade, and every builder, the parser and the displays follow.

### 4.3 The format

Three options for the new `$6`, the **key field**:

| Option | Content | For | Against |
|--------|---------|-----|---------|
| A. bit field | a 4-byte number, bit 0 = rotating | fixed size, trivial to check | no room for the 5-byte key index of section 6 |
| B. prefix byte | empty, or a mode byte, optionally followed by a 5-byte timestamp and an output index | short, cheap to parse with `slice`, carries the key index | a new mode needs a new body |
| C. tuple | a serialized tuple, element 0 the mode, further elements free | extensible without a rule change | longer, and a free element is a free field on every chain (see below) |

**Recommended: B**, with these values:

| `$6` | Meaning | Key of output o |
|------|---------|-----------------|
| empty | fixed key, today's behaviour | the root key, or whatever key the lock names |
| `0x01` | rotating, key index implicit | K(chain ID, timestamp of o) |
| `0x02` ‖ t (5 bytes) ‖ i (1 byte) | rotating, key index stored | the key of 3.2 with slot, tick and index from t and i, the chain ID or zeros; for chains others move (section 6) |

Option C is rejected for the reason of library upgrade 5: a free element on an output others may produce is a free field others may fill. Any value the rule does not interpret is a value an attacker can push onto someone else's chain.

### 4.4 Who may change it

Today `chain()` alone fixes `$6`. The new rule splits the job:

- **`chain()` checks the shape only**: `$6` is one of the forms of 4.3 on every produced chain output, origin included. It no longer ties `$6` to the predecessor.
- **Each lock that lets someone other than the owner move a chain pins `$6`** on the successor, as it already pins the rest. There are two today: `mineLock`, whose successor shape (`_mineSuccessorState`, upgrade 6) pins index values, balance and arguments but leaves the chain constraint to `chain()`, so it gains one check; and `delegateLock`'s target path (section 6). This is the general rule of `ARCHITECTURE.md`: a lock others can spend pins its successor in full.
- **A chain the owner moves itself** (sig-locked, or under the rotating lock of section 5) may change `$6` at any transition: the owner signs.

The alternative, `chain()` keeping `$6` equal to the predecessor unless the predecessor's lock is a signature lock, puts knowledge of locks into the chain constraint, which is lock-agnostic by design. It is safer by default for a future open lock that forgets to pin `$6`, which the general rule already forbids. Not recommended.

**Legacy outputs.** Outputs from before the upgrade carry branch counts in `$6`. The shape check applies to produced outputs only, so the first transition after the upgrade writes a valid key field and the old count disappears. A wallet ignores `$6` on outputs older than the upgrade's slot.

## 5. Indexing

### 5.1 The problem

An output is indexed under each non-empty element of its index-value tuple (`ledger/multistate/utxo_indexing.md`), each entry costing storage deposit. `sigLock` reads its holder from index value 0, and so do the other locks for their master. Under rotation the holder changes at every transition: the entry costs a deposit and nobody ever looks it up, and the owner cannot list its accounts, because none is filed under a value it knows.

### 5.2 The solution: the root holder ID in the index, the current holder in the argument

A rotating chain output is indexed under **R**, the holder ID of the owner's root key, and the current holder moves into the lock's argument, which is not indexed:

- `sigLockRotating(holder)`: index values `(R)`; unlocks by the signature of `holder` only, with no reference unlock (`sigLock`'s reference arm serves many outputs under one key, and here every output has its own). One new symbol; `seq_key_rotation.md` called it `rootLock`.
- The same move applies to every lock that names a holder the owner wants to rotate: the delegation master (section 6), and the sender of a tag-along (5.4).

One query, the outputs indexed under R (`GET /api/v1/get_outputs?index_value=R`), returns every rotating account of the owner. **R is not a trusted index.** The ledger cannot check it: proving control of R would take the root's signature, and a transaction has one. Anyone may produce an output naming any R, as anyone may index an output under someone's holder ID today (the raw index can already be poisoned; Go defends by decoding the lock, `controllerOwnsOutput`). The wallet keeps an output found under R only if the lock's holder is a key it derives for that output: one derivation per output.

### 5.3 Can it be generic?

Every lock reads its parties out of index values by position, through `selfIndexValue(i)`, and the indexer is generic. A generic alternative to one new lock per locked party: a single new constraint element `holder(h)` on the output, and the replaced bodies of `sigLock`, `tagAlong` and the others reading their holder from it when present, instead of from index value 0. It costs one symbol for all locks, but a search through the output's elements in every lock body, on every output, and a second way to read every lock. Not recommended: the locks that need a rotating form are few (5.4), and each new form costs one symbol at most.

### 5.4 Which locks need a rotating form

| Lock | Party that rotates | Rotating form | Symbols |
|------|--------------------|---------------|---------|
| `sigLock` on a chain output | the owner | `sigLockRotating(holder)`, index `(R)` | 1 new |
| `delegateLock` | the master | master in the argument with the cut; index `(R, target)` (section 6) | body replaced |
| `tagAlong` sent by a rotating account | the sender | sender in an argument, index `(R, target)`; the produced-side check (sender = signer) reads the argument | 1 new, or none (below) |
| sequencer output | the controller | `_sequencerKeyFixed` accepts `sigLockRotating` beside `sigLock` | body replaced |
| `chainLock`, `stemLock`, `mineLock` | none: addressed to a chain or to nobody | none | none |
| `htlc`, `sendWithDeadline`, DEX orders | plain-key parties | not needed now | none |

**The tag-along sender.** A rotating account sending a tag-along (a sequencer command, a mine payout, a top-up) is signed by K(o), so today's `tagAlong` files the request under holder(K(o)) and lets it be reclaimed with K(o) in slots 30 to 389. That key is published by the sending transaction itself, so a recovered key could reclaim the request first. Two options:

- **No new symbol:** accept it. The amount is a fee or a top-up; the window is the request's life; the entry under a one-time holder is a small deposit.
- **`tagAlongRotating`:** the sender moves into an argument and the request is filed under R. One new symbol.

Open (section 12). For sequencer commands `seq_key_rotation.md` already avoids the issue with command keys C(t).

### 5.5 The ingate

The ingate keys a sender's pace and its "known in the latest reliable branch" test on the signer's holder ID (`core/resilience.md`). Two changes, as in `seq_key_rotation.md`, section 7:

- a **sequencer transaction** is keyed by its sequencer chain ID, for both rules: a rotating milestone is signed by a holder the branch has never seen. This is a node release of its own, before anyone rotates;
- an **input whose lock names the signer in its argument** (`sigLockRotating`, a delegation's master) makes the signer known, as an indexed `sigLock` input does today.

## 6. Chains moved by others

### 6.1 The problem

A delegation is a chain whose master is the owner, but its outputs are produced by the target sequencer at every transition. The timestamp of the current output is the sequencer's, so it cannot be the master's key index, and the sequencer must not be able to choose or change the master. The same holds for any covenant where a party other than the owner moves the chain.

### 6.2 Options

| Option | How | Verdict |
|--------|-----|---------|
| A. stored key index, changed only by the owner | the key field holds `0x02 ‖ t ‖ i`; the lock pins it on every transition the owner did not authorise; an owner command rotates it | **recommended** |
| B. search | the wallet derives K(chain ID, t) for t going back from the current timestamp until a holder matches | rejected: up to 2^39 candidates, no bound, and a sequencer could make it slow on purpose |
| C. counter of owner actions | the key field holds n; the key is K(chain ID, n) | works, slightly shorter; the timestamp is preferred so that one derivation serves all chains |
| D. master key fixed for the delegation's life | the master writes the key index once, at delegation; it never changes | the starting point of A: enough while the master never acts before the delegation ends |

### 6.3 Option A for delegations

- **At delegation** (the origin, signed by the owner's wallet): the master is holder(K) with K the origin's key, `$6 = 0x02 ‖ t0 ‖ i0` with t0 and i0 the origin's timestamp and output index; index values `(R, target)`; the master's holder in `delegateLock`'s argument after the cut (the 2-byte argument of today keeps today's meaning).
- **Target transitions**: `delegateLock`'s target path already pins the lock and the index values byte for byte; it also pins `$6`. The sequencer can change neither.
- **Owner commands that keep the delegation alive** (the partial withdrawal of 6.4, and an askstop if the delegation is not ended at once): the request is signed by the current master, the key of the stored t and i, whose key it publishes. Its guarantor (the ensure constraint on the request) requires the delegation's successor to carry the new master, holder of the key of the request output itself (its timestamp t_r and index i_r, with the chain ID), and `$6 = 0x02 ‖ t_r ‖ i_r`, which the guarantor reads from its own output ID, so the request needs to carry only the new holder. `delegateLock`'s target path lets the master and `$6` change only when such a request is consumed in the same transaction. The published key is worthless as soon as the transition is final.
- **Top-ups** need no master since upgrade 7 and must never be sent from the master key. They do not rotate anything.
- **The master unlock** (ending or re-delegating) is signed by the current master and ends that master's role: a re-delegation writes a new master and t.

`ensureStopDelegation(chainID, allowance)` has arity 2; the new master can follow the allowance in its second argument, with the body replaced and no new symbol.

### 6.4 Side chapter, after the main design: withdraw from a delegation

The upgrade is a hardfork anyway, so it is the occasion for a **withdraw** command: a tag-along from the master asking the target to pay part of the delegation's balance out while the delegation continues, respecting the sequencer's interests (the advance already paid on a frozen amount, the freeze caps, the minimum balance). It is the main case where the master acts and the delegation lives on, so it is where master rotation through the guarantor (6.3) first matters. To be written as its own chapter once the main design is settled.

## 7. Turning rotation on and off

- **On** is a transition by the owner that sets the key field to a rotating mode and locks the successor to `sigLockRotating(holder(K(o')))` under R. Opt-in, per account.
- **Off** is the reverse: key field empty, successor back under the root's `sigLock`.

**The ledger can enforce the declaration, not the behaviour.** A replaced `_validBranchCounter` can forbid a rotating key field from becoming empty again, but the ledger cannot see whether K(o') is a new key: derivation is private, so an owner who locks every output to the same holder under a rotating flag is indistinguishable from one who rotates. Irreversibility in the ledger therefore protects nothing against the owner and costs a rule.

**Recommendation:** no ledger rule. The reference node and `proxi` treat turning rotation on as permanent: off is refused unless forced with an explicit flag, with a warning that the root key, already published, would control the account again. Open (section 12).

## 8. Applications

### 8.1 Sequencers

The detailed design is `seq_key_rotation.md`; this section lists what this document changes or adds.

- **Switching on.** At chain creation (`proxi node seq init`, with a flag) or later. The node holds the root already (`sequencer.controller_key_file`). Two ways to tell it: a node config key (`sequencer.rotate_keys`, as in the sub-spec), or a sequencer-data key set by `proxi node seq set-params`, which the node reads off its own chain, so the operator switches it on from the wallet without restarting the node. The second leaves the decision on the ledger, visible to delegators; the first needs no data key. Open.
- **The key field.** Rotating milestones carry `$6 = 0x01`; the key of each sequencer output is K(chain ID, its timestamp).
- **The lock.** `sigLockRotating` under R; `_sequencerKeyFixed` (replaced by upgrade 9, requires `sigLock` on every sequencer output) accepts it too.
- **The VRF key stays the root key; it is not rotated** (decided 2026-12-20). The root's public key is published already, and a recovered VRF key signs nothing on a rotating chain and cannot grind (an ECVRF output is unique per key and message); it only reveals the chain's future draws. No rule change: `_seqExtensionShape` lets a period's first transaction keep the VRF key whoever signs it. The reference sequencer stops moving element 3 to the signer's key when they differ, and `proxi node seq init` writes the root's public key on a new chain. Rejected:
  - **rotating every period**: every VRF key change resets the capital fields (M1 restarts, M0 becomes 0), and a branch's lottery capital is read from capital held over a full period, so a chain changing its VRF key every period would stay at lottery capital 0 and never be eligible;
  - **committed rotation** (the next period's VRF key committed by hash a period ahead, a change to it not resetting): a replaced `_seqExtensionShape`, a 33-byte element on every sequencer output and an output locked to the new VRF key at each period's start, for little, since a broken VRF key reveals draws and nothing more.

  The VRF stays elliptic-curve: once those keys can be broken, the lottery needs a post-quantum VRF, outside this design.
- **Commands** (withdraw, set data, askstop, top-up, succession): as in the sub-spec, sections 6 and 7.

### 8.2 Delegations

Section 6, plus:

- the consolidator and `proxi node delegate` master each delegation with its own derived key, list delegations under R, and send top-ups from any key but the master's;
- one master per signer per transaction: a fold of several delegations becomes one transaction per delegation (`seq_key_rotation.md`, section 6.2);
- the askstop and the new withdraw command rotate the master through the guarantor (6.3);
- the cold wallet (`kb/cold_wallet.md`): in key mode the cold key is the root of the masters.

### 8.3 Wallets: the chained account

A separate spec, outlined here. A wallet keeps its funds in one generic chain of its own, instead of `sigLock` outputs under its key:

- **Quantum-resistant** when rotating, and **independent of the key** even when not: the account is the chain ID, and the controlling key can change without moving the funds to a new address.
- **Receiving:** senders address the chain ID, mainly with `chainLock` outputs, which only the chain can spend and which are indexed under the chain ID. A tag-along to the chain works too, but its sender may reclaim it in slots 30 to 389 and anyone may take it from slot 390, so the wallet must fold tag-alongs within 30 slots or treat them as not yet received.
- **Spending:** a transaction signed by K(o) consumes the chain output and the `chainLock` outputs it unlocks through the chain, and returns the change to the chain's successor.
- **Compacting:** `proxi` folds every `chainLock` output and tag-along addressed to the chain into the chain's balance, the counterpart of today's `compact`.
- **Configuration:** a wallet-profile section naming the chain ID and the rotation choice, and a separate set of commands (or a mode of the existing ones) for balance, send, compact and history.
- **Listing:** the chain output under R, the incoming outputs under the chain ID.

### 8.4 Foundries

A foundry is a chain and follows the generic scheme: `sigLockRotating` under R, `$6 = 0x01`, a new key per transition. A foundry delegated to a sequencer is a delegation and follows section 6.

## 9. Implementation steps

The plan is several releases, each usable on its own:

| Step | Kind | Content |
|------|------|---------|
| 0 | node release, no ledger change | the ingate keys sequencer transactions by chain ID (5.5). On every node before anyone rotates. |
| 1 | library upgrade (hardfork) with a node and wallet release | the key field (4); `sigLockRotating` (5); `_sequencerKeyFixed` accepting it; `mineLock` pinning `$6`; the ingate reading controllers from lock arguments; the derivation shared by node and wallet; sequencer rotation (8.1); foundries and generic chains (8.4) |
| 2 | library upgrade, possibly the same as step 1 | delegations: the master in the lock, `$6` pinned on target transitions and rotated by the guarantor (6), the withdraw command (6.4); the rotating tag-along if chosen (5.4) |
| 3 | wallet release, no ledger change | the chained wallet account (8.3) |

Steps 1 and 2 in one upgrade save an activation and cost a bigger review; delegations are the riskier half (they move value on others' transactions), which argues for doing step 2 second unless the withdraw command is wanted sooner.

`kb/dag_semantics.md` and `kb/sync_semantics.md` are untouched: no consensus value reads a key or the key field, and sync does not care who signed.

## 10. Symbols

Target: the minimum (`CLAUDE.md`, working rules). Counted for the recommended options:

| Change | Kind |
|--------|------|
| `sigLockRotating` | new |
| `tagAlongRotating` | new, only if chosen (5.4) |
| the withdraw command's guarantor | new, or a body of `ensureStopDelegation` replaced if one guarantor can serve both (6.4) |
| `_validBranchCounter`, `_validChainProduced` | bodies replaced (4) |
| `_sequencerKeyFixed`, `_mineSuccessorState`, `delegateLock` and its target path, `ensureStopDelegation` | bodies replaced |

Stale names kept, with a comment: `_validBranchCounter` now checks the key field.

## 11. Relation to `seq_key_rotation.md`

That document stays the detailed sequencer design (commands, ingate, exposure window, rollout). This one generalises it. The differences:

| Topic | `seq_key_rotation.md` | This document |
|-------|-----------------------|---------------|
| knowing that a chain rotates | the lock type (`rootLock`) | the key field in `chain()`'s `$6` (4), plus the lock |
| a delegation master's key index | timestamp and output index of the master's output, in `delegateLock`'s argument | `0x02 ‖ t ‖ i` in the key field, pinned by the target path, rotated by the guarantor (6) |
| a master acting on a live delegation | the key stays published until the delegation ends | rotated by the command's guarantor |
| the lock's name | `rootLock` | `sigLockRotating` (open) |
| switching on | node config key, `rotate_keys` | node config or sequencer data (open, 8.1) |
| VRF key | the root key | the root key, decided; rotating every period conflicts with upgrade 9 (8.1) |

## 12. Decisions and open questions

Decided (user), carried over from `seq_key_rotation.md`:

- Rotation is opt-in (2026-12-04).
- The derivation is SLIP-0010 for Ed25519 from the existing key file's seed, its data the chain ID and the timestamp (2026-12-05).
- Nothing about a key is kept in the index values; rotating accounts are listed under the root holder ID (2026-12-05).
- The VRF key of a rotating sequencer stays the root key and is not rotated (2026-12-20).

Open:

1. **The key field in `$6`**, dropping the branch counter: approve the repurposing, and option B (prefix byte) over the bit field or the tuple (4.3).
2. **Who may change `$6`**: shape in `chain()`, pinning in the locks others spend (recommended), or keep-unless-signature-lock in `chain()` (4.4).
3. **The rotating tag-along**: a new symbol, or accept requests filed under one-time holders (5.4).
4. **Irreversibility**: node and wallet policy (recommended) or a ledger rule on the declaration (7).
5. **Switching a sequencer on**: node config, or sequencer data set by `set-params` (8.1).
6. **Steps 1 and 2** in one library upgrade or two (9).
7. **The lock's name**: `sigLockRotating` or `rootLock`.

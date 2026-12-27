# Quantum-resistant accounts: chained accounts with rotating keys

> **MASTER SPEC, draft, not built.** Started 2026-12-20 on `feat/seq-key-rotation`. The general approach to quantum resistance: an account that is a chain, controlled by a key that changes at every transition, offered to every holder as an opt-in quantum-resistant account. The general part covers the scheme, the exposure window, the key derivation, one-time keys, a key field in the chain constraint, indexing under a stable root holder ID, the ingate and chains moved by others. Later chapters apply it to sequencers, delegations, wallets and foundries, followed by the implementation plan in several releases. **Every other document on the topic references this one and does not repeat it**: the sub-specs (section 11) hold only what is specific to their account type. The sequencer sub-spec, `kb/pqai/seq_key_rotation.md`, is to be rewritten from scratch once this document is approved. Read before touching chain-output locks, the chain constraint's arguments, holder indexing, delegation masters, the ingate's sender rules or the sequencer's signing key.

## 1. Why

The threat is a machine that recovers an Ed25519 private key from its public key. Every key that has signed a transaction has published its public key. Today an account keeps one key for life, so an attacker has unlimited time to recover it and then spends everything still locked to it.

A **chained account** is known by its chain ID, not by a key. Its controlling key can therefore change at every transition without changing the account. If it does, each public key is published once, in the signature that spends the one output locked to its holder ID (a hash, which reveals nothing), and stops mattering once that spend is final. The attacker must recover the key between broadcast and finality, seconds instead of months (1.2).

### 1.1 What it does not do

- It does not make Ed25519 post-quantum. It shrinks the exposure of each key to one transition. A post-quantum signature type can later be adopted by the same mechanism: the signature data starts with a type byte, the holder ID hashes the type with the key, and any transition may lock its successor to a holder ID of the new type.
- It does not protect accounts that do not opt in. A plain `sigLock` account keeps its key, as today.
- It does not protect the branch VRF, which is elliptic-curve too and whose key stays the long-lived root key (section 8.1).

### 1.2 The exposure window

K(o), the key of chain output o (section 3), is published when the transaction spending o is broadcast. An attacker who recovers it can sign a conflicting transaction spending o and moving the account (its balance, its identity and, for a sequencer, the delegations targeting it) to a key of its own. That transaction conflicts with the honest one, so it wins only if its side of the conflict gathers more coverage. Within a slot a transaction is endorsed and consumed by later ones and folded into branches, and once it is in the past cone of the latest reliable branch nothing can replace it. The attacker must therefore recover the key in seconds, against months today.

Old keys are worthless: K(o) unlocks only o, which is spent. A key derived but not yet used has not been published.

The design assumes key recovery takes much longer than a few minutes. Under that assumption every window is safe:

| Key | Published at | Worthless after | Typical window |
|-----|-------------|-----------------|----------------|
| K(o), sequencer output | milestone broadcast | finality of that milestone | seconds |
| K(o), other chain output | transition broadcast | finality of that transition | seconds |
| one-time key of a request (3.4) | request broadcast | the request's acceptance, or the end of its window (30 slots) | up to 5 minutes |
| delegation master | its use by a master command | the transition that rotates it, or the delegation's end (section 6) | seconds to the next safe revocation window |
| root key, also a sequencer's VRF key | already published by existing sequencers and by any wallet spending under it | never | signs nothing on a rotating account (3.3) |
| root seed | never | — | — |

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

The derivation is a deterministic, well-known, platform-independent function of the root seed (decided 2026-12-04), its data the chain ID and the timestamp of the transaction (decided 2026-12-05). It was first written for sequencers and applies unchanged to every chained account.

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
| one-time key C(t) | m / P' / 1' / c1' / c2' / slot' / tick' | signs one command of the owner to its own sequencer, sent at timestamp t (3.4); c1, c2 of the sequencer's chain ID |
| landing key | m / P' / 2' / c1' / c2' | the first key of a new root taking over an account, under succession (`kb/control_succession.md`, not built) |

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

### 3.4 One-time keys: how the owner of a rotating account signs a request

**The problem.** The owner of a sequencer sends it commands: withdraw some tokens, change the sequencer data. A command is a separate transaction, made by the owner's wallet, that produces a tag-along output addressed to the sequencer. The ledger guarantees one thing about it: the sender written in the output is the holder ID of the key that signed the transaction. Today the sequencer obeys if the sender is its own controller key, which never changes. On a rotating account there is no such fixed key to compare with, and the current output key K(o) cannot be used: signing a command with it publishes it while o is still unspent.

**The idea.** The wallet and the sequencer node hold the same root seed, so both can compute the same secret key from the same public data without talking to each other. The data is the sequencer's chain ID and the timestamp t of the command's transaction. The key is C(t) (path 1 in 3.2). The wallet signs the command with C(t). The sequencer reads t off the command, computes C(t) itself, and obeys if the sender is holder(C(t)). Only someone with the root seed could have signed it. The next command has another timestamp, so another key: each is used for one command.

**Step by step**, for a withdraw command:

| Step | Who | What happens | Signed by |
|------|-----|--------------|-----------|
| 1. choose | wallet | picks a timestamp t a few slots in the future and computes C(t) | — |
| 2. fund | wallet | sends a small amount (the fee and the storage deposit) to an output F locked to holder(C(t)) | the wallet's ordinary key |
| 3. wait | wallet | waits until F is in the latest reliable branch and time t has come | — |
| 4. command | wallet | makes a transaction with timestamp exactly t that spends F and produces the command, a tag-along with sender holder(C(t)); any change goes back to the wallet | C(t) |
| 5. check | sequencer | reads t from the command's output ID, computes holder(C(t)) from its own root, compares it with the sender; equal: it carries the command out in its next milestone | K(o), as every milestone |

**Why step 2 is needed.** Every transaction spends at least one output of its signer, and C(t) is a new key that owns nothing. So it first gets one small output to spend. Step 2 carries no authority: anybody could send tokens to that holder ID, and the wallet key that signs it need not be protected. Step 3 is needed because nodes drop transactions from a signer that owns nothing in the latest reliable branch (5.5). F is locked with `sigLockRotating` and indexed under R.

**What an attacker gains by recovering C(t)** after step 4 has published it: practically nothing.

- C(t) controls no account. F is already spent.
- It cannot sign a new command for later: the sequencer accepts C(t) only on a command with timestamp t, and takes no tag-along older than 30 slots, about 5 minutes.
- It cannot sign a second command with the same t either: the sequencer accepts one command per t and remembers those of the last 30 slots. A restart loses that memory, which matters only within the same 5 minutes.

**When something goes wrong:**

- *F is not in the latest reliable branch by time t.* Nothing is lost: the wallet picks a new t' and moves F to holder(C(t')), signing with C(t), or returns it to the wallet.
- *The wallet stops after step 2.* It finds F later under R. C(t) is not derived from F's own timestamp but from t, which is later; the wallet always picks t within 30 slots after F, so it tries the at most 30 × 128 = 3,840 timestamps of that range, a fraction of a second.
- *The sequencer does not take the command.* From slot 30 to slot 389 after t the sender may take the tokens back, signing with C(t) again. This is the one case where a published C(t) still controls something: the command's fee, for about an hour.

**Which requests need this.** Only those a receiver obeys because of who sent them:

| Request | Signed by | How the receiver checks it |
|---------|-----------|----------------------------|
| withdraw from a sequencer, set sequencer data | C(t) | computes C(t) from the shared root |
| a master's command on a delegation (askstop, withdraw) | the delegation's current master key, not C(t) | compares the sender with the master written in the delegation; the target sequencer belongs to somebody else and has no access to the owner's root |
| top-up, plain fee | any wallet key | no check: anyone may send it |

The master key too owns nothing but the delegation, so a master's command is funded by the same steps 2 and 3, with the master key in place of C(t). How the master is replaced after it has been published is in section 6.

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

- `sigLockRotating(holder)`: index values `(R)`; the 32-byte holder in the argument; unlocks by the signature of `holder` only, with no reference unlock (`sigLock`'s reference arm, `unlockedByReference`, serves many outputs under one key, and here every output has its own). Produced: the argument 32 bytes, index value 0 32 bytes. One new symbol; the earlier sequencer draft called it `rootLock`.
- The same move applies to every lock that names a holder the owner wants to rotate: the delegation master (section 6), and the sender of a tag-along (5.4).

One query, the outputs indexed under R (`GET /api/v1/get_outputs?index_value=R`), returns every rotating account of the owner. **R is not a trusted index.** The ledger cannot check it: proving control of R would take the root's signature, and a transaction has one. Anyone may produce an output naming any R, as anyone may index an output under someone's holder ID today (the raw index can already be poisoned; Go defends by decoding the lock, `controllerOwnsOutput`). The wallet keeps an output found under R only if the lock's holder is a key it derives for that output:

- **a `sigLockRotating` chain output o:** derive K(o) from the output (its chain-ID field, its timestamp and index, or the key field's stored t and i); it is the owner's if the lock's holder is holder(K(o)). One derivation, or two with a stored key index (3.2);
- **a delegation:** derive the master's key from the key field's stored t and i (section 6); it is the owner's if the master in the lock is its holder. At most two derivations;
- **a funding output of a request** (3.4): not a chain output. It is the owner's if the lock's holder is the master of one of its delegations, or holder(C(t)) for one of its sequencer chains and a t within 30 slots after the output's own timestamp. Only leftovers of interrupted requests are found this way.

No local lists, and no search except the short one for leftovers: everything is found from the ledger and the root seed.

**Privacy.** Everything an owner controls through rotating keys is linked to R on the ledger, by design. Today the same holds for an owner with one key; an owner wanting unlinked holdings uses several roots.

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

Open (section 12). Requests that carry authority are never signed by K(o): sequencer commands are signed by C(t), master commands by the delegation's master key (3.4).

### 5.5 The ingate

The ingate holds each sender to a pace and drops a non-branch transaction whose signer owns nothing in the latest reliable branch (`checkSenderPace`, `isHolderKnownInLRB`, `core/core_modules/txinput_queue/txinput_queue.go`; `core/resilience.md`). Both key on the signer's holder ID, and "owns" is read from the index. With rotation:

- a milestone that extends an own milestone not yet in the latest reliable branch is signed by a holder the branch has never seen, and the sequencer pace, kept per holder ID, would never bind. **A sequencer transaction is keyed by its sequencer chain ID** for both rules: it is known if its chain ID has an output in the latest reliable branch state (one point lookup), and its pace is kept per chain ID, which is what the pace meant all along;
- a `sigLockRotating` output is indexed under R, not under its holder, so **an input whose lock names the signer in its argument**, a `sigLockRotating` holder or a delegation's master, makes the signer known, as an indexed `sigLock` input does today. The inputs are checked first already (`IsKnownController(..., inputs...)`), so this is a change in how an input's controller is read, not a new lookup.

The first change must be on every node before any sequencer rotates, so it ships in a node release of its own ahead of everything else (section 9); the second ships with the library upgrade that brings `sigLockRotating`. `core/resilience.md` is updated with both.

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

The sequencer sub-spec (`kb/pqai/seq_key_rotation.md`, to be rewritten from scratch once this document is approved) designs the node: signing, start-up, configuration, the controller commands and succession. It must meet the following, fixed here:

- **Switching on.** At chain creation (`proxi node seq init`, with a flag) or later. The node holds the root already (`sequencer.controller_key_file`, whose seed is the root). Two ways to tell it: a node config key (`sequencer.rotate_keys`), or a sequencer-data key set by `proxi node seq set-params`, which the node reads off its own chain, so the operator switches it on from the wallet without restarting the node. The second leaves the decision on the ledger, visible to delegators; the first needs no data key. Open.
- **The key field and the lock.** Rotating milestones carry `$6 = 0x01` and lock their successor to `sigLockRotating(holder(K(o')))` under R; the key of each sequencer output is K(chain ID, its timestamp, its index). `_sequencerKeyFixed` (replaced by upgrade 9, requires `sigLock` on every sequencer output) accepts `sigLockRotating` too. Everything else a milestone consumes (tag-alongs, delegations) is unlocked through the chain, not by the signature.
- **The VRF key stays the root key; it is not rotated** (decided 2026-12-20). The root's public key is published already, and a recovered VRF key signs nothing on a rotating chain and cannot grind (an ECVRF output is unique per key and message); it only reveals the chain's future draws. No rule change: `_seqExtensionShape` lets a period's first transaction keep the VRF key whoever signs it. The reference sequencer stops moving element 3 to the signer's key when they differ, and `proxi node seq init` writes the root's public key on a new chain. Rejected:
  - **rotating every period**: every VRF key change resets the capital fields (M1 restarts, M0 becomes 0), and a branch's lottery capital is read from capital held over a full period, so a chain changing its VRF key every period would stay at lottery capital 0 and never be eligible;
  - **committed rotation** (the next period's VRF key committed by hash a period ahead, a change to it not resetting): a replaced `_seqExtensionShape`, a 33-byte element on every sequencer output and an output locked to the new VRF key at each period's start, for little, since a broken VRF key reveals draws and nothing more.

  The VRF stays elliptic-curve: once those keys can be broken, the lottery needs a post-quantum VRF, outside this design.
- **Controller commands** (withdraw, set sequencer data): signed by one-time keys C(t) of the sequencer's chain (3.4); the sequencer accepts a command only if its sender is holder(C(t)) for the request's timestamp t, at most one per t.
- **The ingate** keyed by sequencer chain ID before anyone rotates (5.5).
- **Succession** (`kb/control_succession.md`, not built): the handoff locks the chain to the new root's landing key (3.2) under the new root's holder ID.
- **What the sequencer needs from a delegation's master:** nothing beyond its holder ID, read from the lock to authenticate an askstop. It never needs a master's key.

### 8.2 Delegations

Section 6, plus:

- **Authentication is unchanged.** The ledger requires the sender of an askstop carrying an allowance to equal the master (`_decreaseWithinAllowance`), and the sequencer checks the same for every askstop (`req_askstop.go`). With the master in the lock, both read it from there; a request signed by the master's key passes both.
- **Exposure.** The master key is published by a master command. With rotation through the guarantor (6.3) it is worthless once that transition is final; a master unlock ends its role at once. A delegation the owner never commands publishes nothing.
- **Funding.** The master owns nothing but the delegation, frozen when an askstop is needed, so a command is funded first, steps 2 and 3 of 3.4.
- **One exit per transaction.** A transaction has one signer, so a master-path transaction can unlock only delegations mastered by its signer. The consolidator's folds and re-delegations, which today unlock several delegations in one transaction signed by the wallet key, become one transaction per delegation.
- **Top-ups** need no authority since upgrade 7. The wallet sends them from any key but the master's, so topping up publishes nothing.
- **Wallet side.** The consolidator and `proxi node delegate` master each delegation with its own derived key and list delegations under R.
- **Cold wallet** (`kb/cold_wallet.md`): in key mode the cold key is the root of the masters; in address mode the cold key stays off the machine, the master stays the cold holder ID in the index values (a 2-byte lock argument, today's form), and it is published only when the user first signs with it.

### 8.3 Wallets: the chained account

A separate spec, outlined here. A wallet keeps its funds in one generic chain of its own, instead of `sigLock` outputs under its key:

- **Quantum-resistant** when rotating, and **independent of the key** even when not: the account is the chain ID, and the controlling key can change without moving the funds to a new address.
- **Receiving:** senders address the chain ID, mainly with `chainLock` outputs, which only the chain can spend and which are indexed under the chain ID. A tag-along to the chain works too, but its sender may reclaim it in slots 30 to 389 and anyone may take it from slot 390, so the wallet must fold tag-alongs within 30 slots or treat them as not yet received.
- **Spending:** a transaction signed by K(o) consumes the chain output and the `chainLock` outputs it unlocks through the chain, and returns the change to the chain's successor.
- **Compacting:** `proxi` folds every `chainLock` output and tag-along addressed to the chain into the chain's balance, the counterpart of today's `compact`.
- **Configuration:** a wallet-profile section naming the chain ID and the rotation choice, and a separate set of commands (or a mode of the existing ones) for balance, send, compact and history.
- **Listing:** the chain output under R, the incoming outputs under the chain ID.

**Plain `sigLock` funds** publish their key at the first spend and reuse it. The alternative to a chained account, each change output sent to a fresh `sigLockRotating` under R, multiplies keys and outputs and is not proposed. Until a wallet moves its funds into a chained account, a root that is also its wallet key keeps them under a published key, as today.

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

Library upgrade 9, active since slot 447960, already separated the VRF key from the controller: every existing sequencer's VRF key is its current controller key, the root, with no reset, and the controller may change at any transition.

**Existing accounts.** Nothing moves on its own. An operator switching rotation on changes nothing else: same key file, same chain ID, same delegations, same name and data; the next milestone, signed by the root key that locks the chain today, locks its successor under `sigLockRotating` and delegators see nothing. Existing delegations and chains keep their form until their next owner transition.

**Rotation before step 1.** Since upgrade 9 a chain could already rotate with plain `sigLock`, at the price of a useless index entry per transition, no listing under R and no key field. It would move to `sigLockRotating` at its first transition after step 1. Open (section 12).

Steps 1 and 2 in one upgrade save an activation and cost a bigger review; delegations are the riskier half (they move value on others' transactions), which argues for doing step 2 second unless the withdraw command is wanted sooner.

`kb/dag_semantics.md` and `kb/sync_semantics.md` are untouched: no consensus value reads a key or the key field, and sync does not care who signed.

## 10. What changes where

| Area | Change |
|------|--------|
| Ledger | the key field (4); `sigLockRotating` (5); `_sequencerKeyFixed` accepting it; `mineLock` pinning `$6`; `delegateLock` with the master in its argument, `$6` pinned and rotated by the guarantor (6); the withdraw command (6.4) |
| Ingate | sequencer transactions keyed by sequencer chain ID; controllers read from `sigLockRotating` and delegation locks (5.5) |
| `ledger` (Go) | the chain constraint's key field in the parser and builders, the branch counter gone; the `sigLockRotating` constraint; the delegate lock's master from its argument; wallet classifiers and `AddSimpleInput` accept `sigLockRotating`; `LockFromOutputElementsWithLib` and `controllerOwnsOutput` decode it |
| `ledger/txbuildercore` | SLIP-0010 for Ed25519 from a proven library (or the standard library's HMAC-SHA512) with its test vectors and the paths of 3.2, shared by node and wallet; `sigLockRotating`, the key field and the new delegation lock in the compose recipes |
| API | the branch counter gone from chain displays, the key field shown; `get_outputs` lock-type filters for `sigLockRotating` |
| sequencer | per the sequencer sub-spec (8.1) |
| `consolidator`, `proxi node delegate`, `proxi node summary` | masters derived per delegation, listing under R (8.2) |
| `proxi` | the derivation, listing under R, one-time key funding (3.4); the chained wallet account (8.3) |
| Documents | `core/resilience.md`, `ledger/multistate/utxo_indexing.md`, `sequencer/txbuilder_seq/commands.md`, `kb/control_succession.md`, `kb/consolidate.md`, `kb/cold_wallet.md`; the operator and wallet pages on the docs site |

### 10.1 Symbols

Target: the minimum (`CLAUDE.md`, working rules). Counted for the recommended options:

| Change | Kind |
|--------|------|
| `sigLockRotating` | new |
| `tagAlongRotating` | new, only if chosen (5.4) |
| the withdraw command's guarantor | new, or a body of `ensureStopDelegation` replaced if one guarantor can serve both (6.4) |
| `_validBranchCounter`, `_validChainProduced` | bodies replaced (4) |
| `_sequencerKeyFixed`, `_mineSuccessorState`, `delegateLock` and its target path, `ensureStopDelegation` | bodies replaced |

Stale names kept, with a comment: `_validBranchCounter` now checks the key field.

## 11. Sub-specs

This document is the master spec. Each sub-spec references it and holds only what is specific to its account type:

| Account type | Sub-spec | State |
|--------------|----------|-------|
| sequencers | `kb/pqai/seq_key_rotation.md` | the draft of 2026-12-05, its generic parts moved here; to be rewritten from scratch once this document is approved, meeting 8.1 |
| delegations | section 6 and 8.2 here; the withdraw command as its own chapter (6.4) | not written beyond this document |
| the chained wallet account | a separate spec (8.3) | not written |
| foundries | section 8.4 here | nothing beyond the generic scheme |

Until the sequencer sub-spec is rewritten, its remaining text is input, not design. Where it differs from this document, this document holds:

| Topic | Sequencer draft | This document |
|-------|-----------------|---------------|
| knowing that a chain rotates | the lock type (`rootLock`) | the key field in `chain()`'s `$6` (4), plus the lock |
| a delegation master's key index | timestamp and output index of the master's output, in `delegateLock`'s argument | `0x02 ‖ t ‖ i` in the key field, pinned by the target path, rotated by the guarantor (6) |
| a master acting on a live delegation | the key stays published until the delegation ends | rotated by the command's guarantor |
| the lock's name | `rootLock` | `sigLockRotating` (open) |
| switching on | node config key, `rotate_keys` | node config or sequencer data (open, 8.1) |

## 12. Decisions and open questions

Decided (user):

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
8. **Rotation with plain `sigLock` before step 1** (9): offer it, or wait.

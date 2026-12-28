# Key rotation for sequencers

> **TO BE REWRITTEN FROM SCRATCH** once the master spec `kb/pqai/pqai.md` is approved. Draft of 2026-12-04, revised 2026-12-05; its generic parts moved to `pqai.md` on 2026-12-20 (why and the exposure window, the key derivation, how requests are authorised, indexing under the owner ID and listing, privacy, delegation masters and commands, the ingate, accounts beyond chains, rollout and migration). What remains is the sequencer-specific part of the old draft, kept as input for the rewrite, not as design; where it differs from `pqai.md`, `pqai.md` holds. The rewrite must meet `pqai.md`, section 8.1. The lock is named `sigLockRotating` here as in `pqai.md` (the old draft's `rootLock`); the key field of `pqai.md` section 4 is not yet reflected.

## 1. Scope

Everything a sequencer needs beyond the generic scheme of `pqai.md`: how the node signs, starts and is configured, and how its controller commands and succession are authenticated. The VRF key stays the permanent key (`pqai.md`, 8.1, decided 2026-12-20).

## 2. The sequencer node

### 2.1 Signing

- `SeqTxBuilder` takes the seed instead of a fixed key pair. A milestone spending chain output o signs with K(o) and locks its successor o' to `sigLockRotating(holder(K(o')))` with index values `(owner ID)` (today the successor copies the predecessor's lock, `txbuilder_seq.go`, `buildSequencerAndStemOutputs`). o' is the sequencer output of the milestone being built, so its timestamp and index are the builder's own. The branch VRF proof uses the permanent key, which element 3 names.
- Everything else a milestone consumes (tag-alongs, delegations) is unlocked through the chain, not by the signature, so nothing else changes in the builder.
- `ControllerKeys()` in `sequencer/v3/task/task.go` becomes a function of the output being spent and the one being produced.

### 2.2 Start-up

`checkSequencerStartOutput` (`sequencer/v3/sequencer.go`) accepts the start output if its lock is `sigLockRotating(holder(K(o)))`, or the permanent key's own `sigLock` (a chain not yet rotated). Anything else refuses to start, as today.

### 2.3 Configuration

`sequencer.controller_key_file` keeps its name and meaning: the key file whose seed derives all keys. One new key, `sequencer.rotate_keys`, opt-in for good (default `false`), decides whether the next milestone locks its successor to `sigLockRotating(holder(K(o')))` or back to the permanent key's `sigLock`. Either way the node can always sign the chain's current output, so switching it off and on is safe. One seed may serve several sequencers, on one node or several.

## 3. Commands: who sent it

A sequencer command is a tag-along output whose sender the ledger pins to the producing transaction's signer (`sequencer/txbuilder_seq/commands.md`). A transaction has one signature, so the signer must also own the transaction's inputs. Both facts shape the scheme.

| Code | Command | Today | With rotation | Ledger change |
|------|---------|-------|---------------|---------------|
| 0 | no request | none | none | no |
| 1 | withdraw | sender = the sequencer's fixed key (node policy) | sender = the one-time command key of the request's timestamp (3.1) | no |
| 2 | set sequencer data | same as withdraw | same as withdraw (3.1) | no |
| 3 | ask to stop | sender = the delegation's master; the allowance checked by the ledger | sender = the delegation's stop key, otherwise as today (`pqai.md`, 6.2) | yes |
| 4 | top up | anyone, since upgrade 7 | unchanged; sent from any key, never the master's | no |
| 5, 6 | grant, claim (`kb/control_succession.md`, not built) | — | adapted (3.2) | no |

### 3.1 Withdraw and set sequencer data

See `pqai.md`, section 8.1: each command is signed by a one-time command key derived from its timestamp; the node recomputes the key from the shared seed and compares the sender.

### 3.2 Succession (not built)

`kb/control_succession.md` moves control by granting a successor holder ID, which then claims. Under rotation the handoff milestone must lock the chain to a key the old node cannot derive. The claim request therefore carries a landing holder ID L, the holder of the new owner's landing key for the chain (`pqai.md`, section 3.2), and the new owner ID; the handoff milestone locks to `sigLockRotating(L)` under the new owner ID; the new node accepts an output locked to its landing key at start-up (2.2) and rotates from its first milestone. The grant names a command key of the successor, used once by the claim. To be settled when succession is built.

## 4. What changes where, sequencer side

The generic changes are in `pqai.md`, section 9.

| Area | Change |
|------|--------|
| `sequencer/txbuilder_seq` | signing with K(o), successor under `sigLockRotating`, VRF with the permanent key; commands 1 and 2 checked against the command key; askstop by the stop key |
| `sequencer/v3` | start-up check (2.2), `rotate_keys` |
| `proxi node seq` | `withdraw`, `set`: signed by a command key, funded first; `init`: the origin under `sigLockRotating` when rotating; `info`: the rotating controller |


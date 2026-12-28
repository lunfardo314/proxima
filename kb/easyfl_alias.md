# Aliases for EasyFL functions

> **SPEC, draft, not built.** Written 2026-12-28, branch `feat/easyfl-alias`. A function of an EasyFL library may carry a second name, its alias, so that an old symbol can be renamed without breaking anything that uses the old name. The change is in the `easyfl` repository; Proxima uses it through a library upgrade. Read before renaming a ledger symbol or touching the library hash or the library JSON.

## 1. Why

A function is identified in bytecode by its code, not its name. The name (`sym`) is still fixed for good:

- it is part of the library hash (`funDescriptor.write` in `engine/serde_tools.go`), so changing it changes the ledger's identity;
- wallets and scripts compile source text that uses it;
- Go code recognises locks and constraints by it.

An upgrade can replace a function's body but not its name, so names go stale. An example is `_sequencerKeyFixed`, which since upgrade 9 no longer fixes the key.

## 2. The rule

A function has one permanent name, `sym`, and at most one **alias**.

- **Compiling:** both names give the same bytecode, also in the prefix form `#name`.
- **Uniqueness:** no name may be used twice, whether as a name or as an alias.
- **`sym` never changes.** Everything that compares names in code uses `sym`.
- **The alias is what people should see:** the explorer, `proxi` and documentation show it where there is one.
- **An alias is set once** and is then neither changed nor removed, since source text may already use it.

An alias takes no function code.

## 3. The alias is part of the library hash

A wallet receives the library from a node and checks it against the hash the ledger commits to (`kb/library_proof.md`). Anything outside the hash is unverified. With an unverified alias, a dishonest node could swap two aliases, and the wallet would compile a different function from the one written in the source.

So the alias is hashed, and setting one takes a library upgrade. It can ride along with an upgrade made for other reasons.

**Encoding.** A library without aliases must keep its present hash. Today each function's record ends with one byte, 0 or 1, for `immutable`. That byte becomes a set of flags: bit 0 is `immutable`, bit 1 means that an alias follows, as one length byte and the name. Existing records do not change, and a record with an alias cannot be mistaken for one without.

## 4. Changes in `easyfl`

| Place | Change |
|-------|--------|
| `funDescriptor`, `FuncDescriptorJSON` | field `alias`; in JSON `"alias"`, omitted when empty |
| `funDescriptor.write` | the encoding of section 3 |
| library lookup | a separate map from alias to function, consulted by `FunctionByName` and `existsFunction`. Not `funByName`: `FunctionSymbols` and `ToJSON` list that map, and each function would appear twice |
| `IntroduceUpdate` | an entry with only `sym` and `alias` sets the alias and leaves the body alone; allowed for embedded and immutable functions too. An entry with a body may carry an alias as well |
| replacing a body | keeps the alias |
| `Clone`, `MustFuncDescriptor` | copy the alias |
| `DecompileBytecode`, `ParseBytecodeOneLevel` | unchanged, they return `sym` |
| new display form of the decompiler | writes the alias where there is one; its output compiles back to the same bytecode |

**Local scripts** look up library names first, so a new alias can hide a function of the same name in a script's source. Scripts already compiled are not affected.

**What an alias cannot rename:** the texts of `!!!` errors, which are compiled into the bytecode, and names in old library versions, which stay as they were.

## 5. Changes in Proxima

- `ledger`, `ledger/txbuildercore`: none in how locks are recognised, since they compare `sym`.
- The explorer, `proxi` and the wasm wallet use the display form.
- Aliases of an upgrade are listed in a small JSON file beside its `.easyfl` source.
- `ledger/upgrade.md` documents the field.

## 6. Compatibility and order of releases

An `easyfl` without this feature ignores the unknown `alias` field, computes a different hash and refuses the library. It fails safely, but it fails. Therefore:

1. The `easyfl` change is released. No hash changes.
2. A node and wallet release takes it in. No ledger change.
3. A later library upgrade sets the first aliases. By its slot every node must run the release, as always, and **every wallet too, even one that otherwise needs no update**.

## 7. Tests

- The hash of the base library and of every library version of the running ledger is the same before and after the change.
- Source with the name and with the alias compiles to the same bytecode, `#name` included.
- A name already used is refused, as a name or as an alias, within one upgrade and across upgrades.
- JSON with aliases reads back to the same hash; two libraries differing only in an alias have different hashes.
- The display form compiles back to the same bytecode.
- `VerifyLibraryCommitment` rejects a library with a changed alias.

## 8. Open questions

1. **The alias in the hash** (recommended, section 3), or outside it, for display only and never accepted by the compiler. The second needs no library upgrade but does not let anyone write the new name in source.
2. **One alias for good** (recommended), or a list, which would allow renaming again.
3. **Which symbols get an alias first.** To be collected when the feature is built.

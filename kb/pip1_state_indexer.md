# PIP-1: State indexer (requirements draft)

> **DRAFT**: Proxima Improvement Proposal 1, requirements only, open for public discussion. Nothing is built. Once agreed, it becomes the specification the implementation follows.

## 1. Summary

The state indexer is a separate program that keeps a copy of the ledger state (the set of unspent outputs, UTXOs) in an SQLite database, indexed by values that wallets and tools need to search by: account, delegation master, target sequencer, chain ID, lock type, chain kind, native token, and others. It follows the node: each time the node commits a new branch, it sends the branch's state changes to the indexer, which updates its indices for that branch. The indexer answers queries through its own API.

The indexer makes searching faster and more flexible. It does not replace the ledger state: the node's state trie stays the only authority on whether an output belongs to a branch's state.

## 2. Motivation

The node already indexes the state inside the trie. Each output carries a tuple of index values (position 1 of the output), and every non-empty value becomes a trie entry (`ledger/multistate/utxo_indexing.md`). That index is part of the committed state. It has three limits:

- **Fixed criteria.** An output is found only by the values its lock puts in the tuple. Searches by lock type, chain kind, token ID, amount, age, or a field inside a lock's arguments are not possible without scanning the whole state.
- **It costs the user.** Every index value is a trie row and is charged in the storage deposit. Adding a criterion to a lock makes every output that uses it more expensive, so the in-state index is kept small on purpose.
- **Speed.** Each lookup walks the trie. Large accounts and repeated queries (wallets, explorers, the consolidator, sequencer rating) put that load on public nodes.

An index kept outside the ledger can use any criteria, costs the ledger nothing, and answers from plain database tables.

## 3. Scope

In scope: maintaining the UTXO set of recent branches, indexing it by extracted values, answering queries about it, and the feed from node to indexer.

Out of scope:

- Inclusion proofs. The indexer holds no state root commitment and proves nothing.
- Transaction history: spent outputs, transaction bodies, the DAG. That is the dagstore's role.
- Submitting transactions, signing, or anything that changes the ledger.
- Consensus. No node decision ever reads the indexer.

## 4. Trust model

- **T1.** The trie is authoritative. An output is in a branch's state if and only if the node's state for that branch says so.
- **T2.** The indexer is trusted by whoever uses it. A wallet that builds a transaction from wrong indexer data (an output that is already spent, missing or made up) produces a transaction the ledger rejects. Funds cannot be stolen this way, because the ledger checks every input. Wrong data can still cost the user: a failed transaction, a misleading balance, or an output that never shows up.
- **T3.** Every answer names the branch it describes (branch ID and that branch's state root), so the caller can check any output against a node it trusts (`get_output`, or a node's inclusion proof).
- **T4.** A wallet must not treat the indexer as the source of truth for value-critical decisions without that check. The reference wallet (`proxi`) should verify the inputs it spends against the node before submitting.

## 5. Architecture requirements

- **A1. A separate process.** The indexer runs as its own process, on the same machine as the node or elsewhere.
- **A2. A separate repository.** The indexer lives in its own repository. It may import proxima packages (ledger types, output parsing, the wallet library). Proxima never imports the indexer and has no `go.mod` entry for it. This is the same rule as for the dagstore.
- **A3. The node does not depend on the indexer.** A node runs unchanged with no indexer, with an indexer that is slow, or with one that is down. A slow or unreachable indexer never blocks attachment, commit or any node work: the node drops or buffers its sends within a fixed bound and moves on.
- **A4. Opt-in on the node.** The node sends branch mutations only to indexers it is configured for. The default is none, and an unconfigured node does nothing extra.
- **A5. SQLite storage.** The indexer keeps its data in an SQLite database. Its schema belongs to the indexer and is versioned. A schema change may require a rebuild (R8).
- **A6. Its own API.** The indexer serves queries through its own API (section 8). The node API is not extended for indexer queries.
- **A7. One node per indexer.** An indexer follows exactly one node at a time. Following several nodes for redundancy is not required (Q6).

## 6. Input: the branch mutation feed

- **F1. What is sent.** For every branch the node commits, the node sends a record containing:
  - the branch ID and the ID of its baseline (the branch its stem names as predecessor);
  - the branch's state root;
  - the branch's mutation set: outputs added, with their full bytes, and outputs deleted, by ID;
  - the slot and the ledger library version in force for the slot (needed to parse outputs).
- **F2. The final mutation set.** It is the set actually written to the state, including what is added or removed at commit beyond the past cone: the library upgrade UTXO injected at an upgrade slot, and outputs removed by a ledger rule such as the burn of library upgrade 8. The indexer's copy of a branch must match the node's state exactly.
- **F3. Sent after commit.** A record is sent only once the branch state has been written. Today a branch commit is deferred until the state is first read, so the send must follow the real write, not the attacher's decision.
- **F4. Every committed branch, not only the reliable lineage.** Competing branches of one slot are all sent, because a wallet may need to query any of them, and the latest reliable branch can move from one lineage to another.
- **F5. Order.** A branch's record is sent after its baseline's record. If the indexer receives a branch whose baseline it does not have, it asks for the missing records (F6) or rebuilds from a full state (R7).
- **F6. Catch-up on request.** The indexer can ask the node for the record of a given branch, or for every branch committed over a slot range, in order to fill gaps after a restart or a disconnect. The node answers from what it still holds, and says so when it no longer holds a record.
- **F7. Deletes carry IDs only.** A deleted output is identified by its output ID. The indexer already holds that output (it was added in an earlier branch or in the starting state), so it does not need the bytes again.
- **F8. Transport.** To be decided (Q1). Requirements on it: authenticated, bounded memory on the node side, and no inbound connection from the indexer that the node has not been configured to accept.

## 7. Index requirements

- **I1. Branch-exact state.** For each branch it holds, the indexer answers exactly the UTXO set of that branch's state, no more and no less. Every output it returns for a branch is in that branch's state, and every output in that state that matches the query is returned.
- **I2. Many branches at once.** The indexer holds the states of all branches within a retention window (R5), including competing ones, without a full copy per branch: shared outputs are stored once and each branch is a delta on its baseline. How this is stored is up to the implementation (Q3).
- **I3. Extracted index values.** The indexer parses each output and stores the values it is searched by. The first set (to be finalized in discussion, Q2):

| Criterion | Source |
|-----------|--------|
| in-state index values | every element of the index-value tuple, exactly as the trie indexes them, so every in-state lookup is also possible here |
| account (holder ID) | `sigLock` holder |
| delegation master | `delegateLock` master |
| target chain | `delegateLock` target, `tagAlong` target |
| tag-along sender | `tagAlong` sender |
| chain ID | chain constraint |
| chain kind | none, sequencer, delegation, foundry, mine, other (`ClassifyChain`) |
| lock type | the lock's root function name, or "unknown" for a custom lock |
| native token | token ID and amount, for outputs carrying tokens |
| amount | the token balance, so queries can filter and sort by it |
| creation slot | from the output ID |
| sequencer data | for sequencer outputs, the fields a wallet ranks targets by |
| reclaimable dust | outputs anyone may claim (`get_cleanable_outputs` today) |

- **I4. New criteria without node changes.** Adding a criterion changes only the indexer: a new parser, then a rebuild or backfill. It never needs a ledger, library or node change.
- **I5. Generic by default.** An output with a lock the indexer does not recognize is still stored and indexed by its in-state index values and lock type "unknown". Nothing is dropped because it could not be parsed.
- **I6. Parsing under the right library.** Outputs are parsed with the ledger library in force for their slot, obtained and checked the way the wallet does it (`kb/library_proof.md`). The indexer never uses the node's in-process ledger singleton.
- **I7. Deterministic.** Two indexers fed the same records hold the same index. A rebuild gives the same result as following the node.

## 8. Query API requirements

- **Q-API1. A branch is chosen per query.** Every query names a branch ID, or asks for the latest reliable branch as seen by the followed node. The default is the latest reliable branch.
- **Q-API2. Every answer names its branch.** It carries the branch ID, its slot and its state root (T3), and whether that branch is still the followed node's latest reliable branch or on its lineage.
- **Q-API3. Lookups.** At least: outputs by each criterion of I3; one output by output ID; a chain's current output by chain ID; and combinations, such as the delegations mastered by X with target Y, or the outputs of holder X that carry token T.
- **Q-API4. Aggregates.** Count and sum of balances for a query, without returning every row, for balances and summaries (`proxi node summary`, account totals).
- **Q-API5. Paging.** Every list is paged with a stable order and a cursor that stays valid for the same branch.
- **Q-API6. Status.** The followed node, the newest branch indexed, the latest reliable branch, the retention window, how far behind the node the indexer is, and the schema version.
- **Q-API7. Format.** HTTP with JSON. Output bytes are returned raw (hex), so a wallet parses and checks them itself. Parsed fields may be returned alongside, for convenience only.
- **Q-API8. Read-only and safe to expose.** The API changes nothing. Running it publicly is supported, with request limits configured by the operator.

## 9. Operation and robustness

- **R1. Starting state.** An indexer starts from the full state of one branch (a node snapshot, or a state stream from the node), then follows mutations from there.
- **R2. Restart.** After a restart the indexer resumes from what it has stored and fills the gap through F6. If the gap is out of the node's reach, it rebuilds (R7).
- **R3. Atomic per branch.** A branch's mutations are applied in one database transaction. A crash leaves the database at a branch boundary, never in between.
- **R4. Checking itself.** After applying a branch, the indexer checks what it can from the record alone: every deleted output was present in the baseline, no added output was already present, and the total of amounts matches the branch's supply when the record carries it. On a mismatch it marks the branch as not trusted and rebuilds from a full state. It never serves a branch it knows is inconsistent.
- **R5. Retention.** Branches older than a configured window (in slots) behind the latest reliable branch are dropped, and so are branches that can no longer become reliable. The latest reliable branch and its lineage within the window are always kept.
- **R6. Pace.** In normal operation the indexer applies a branch within a fraction of a slot, so that queries about the latest reliable branch are current. The numbers depend on load and are set in Q5.
- **R7. Rebuild.** A full rebuild from a branch's state is always possible and is the answer to any inconsistency, schema change or gap.
- **R8. Metrics.** Prometheus metrics for lag behind the node, branches applied, rebuilds, database size and query rate, named in the style of the node's metrics.

## 10. What changes in the node

Kept to the minimum, all opt-in (A4):

- a config section naming the indexers this node feeds and how they authenticate;
- sending the branch record (F1) after each branch commit, without blocking the node (A3);
- answering catch-up requests (F6) from what the node holds;
- serving a starting state (R1). The existing snapshot may be enough.

No ledger change, no library change, no hardfork.

## 11. Open questions

- **Q1. Transport.** A protocol over the existing peering layer (as for the dagstore), or a stream on the node API (as for `dag_vertex_stream`), or the indexer pulling records? The dagstore channel already has trusted peering and opt-in configuration; an API stream is simpler for third parties.
- **Q2. The first set of criteria.** Which of I3 are needed for version 1, and which can come later? Are lock arguments beyond the index-value tuple worth indexing generically?
- **Q3. Storing many branches.** Rows with "added in branch" / "deleted in branch" columns and a branch ancestry table, or a full table for the latest reliable branch plus small deltas for the others? This affects query cost on non-reliable branches.
- **Q4. Can the node rebuild a past record?** A record the node no longer holds could be rebuilt by comparing two branch states in the trie. That is expensive, and may be better replaced by a rebuild (R7).
- **Q5. Targets.** Ingest time per branch, query time, and database size for a state of a given size. To be measured on the live network, not taken from the testnet's current load.
- **Q6. Several nodes.** Should an indexer be able to follow two nodes and compare their records, as a check against a faulty node?
- **Q7. Wallet integration.** Does `proxi` gain an optional `indexer.url` in the wallet profile, and which commands use it? How does it check outputs against the node (T4)?
- **Q8. Ownership.** Who runs public indexers, and are they listed beside the public nodes?
- **Q9. Oracle values.** Are oracle values (`kb/oracle_data.md`) indexed, and how exactly? There are two different things to index. The first is the declared key/value pairs carried by a sequencer output in the state: these arrive with the mutation set and can be indexed like any other output field (by key, by sequencer, by value). The second is the oracle data of a branch: the table key → (sequencer ID → value) derived from the branch's whole delta. It is not part of the state, and most of the transactions it comes from never appear in the mutation set, so the indexer cannot derive it from mutations. Should the node add the branch's oracle data (or its txstore entry) to the branch record, with the indexer checking it against the stem commitment? Should the indexer keep the oracle history of branches beyond the UTXO retention window, so it can answer queries such as the values of key K over a slot range, weighted by capital?
- **Q10. Starting point.** Does the indexer start from a particular snapshot? Options: a node snapshot file (`get_snapshot`) of a recent branch, a state stream of the current latest reliable branch from the followed node, or genesis followed by replay (possible only while the node still holds every record). How does the indexer check a starting state (its root against the branch's state root, as the node does when it loads a snapshot)? And may two indexers that started from different snapshots be expected to agree from the later branch on (I7)?
- **Q11. Practical retention periods.** How many slots of branches does the indexer need to keep in practice? Competing branches stop mattering once the latest reliable branch has passed them, which on the live network usually takes a few slots. Wallets building transactions need only the latest reliable branch and the branches just after it. Explorers and audits may want older states. How does the cost (disk, and the time to apply a branch and to drop an old one) grow with the window? Should old states be kept only for the reliable lineage, and how far back does the followed node keep branch states, since that bounds catch-up (F6)?

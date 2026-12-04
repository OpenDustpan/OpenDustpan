## Context

A grant and a member add are act-as paths. On main the reach check runs before the write transaction. This change keeps that check and adds a second cover check inside the write transaction, and stores the approved reach. The check before the transaction stays as a defense-in-depth layer: it refuses a non-covering caller before the write takes any lock, and it does not rely on the check in the transaction. Removing it is a defect of the implementation.

## Decisions

1. **Check inside the transaction.** Compute reach with the shared reach function. The grant and the member add compare cover in the write transaction. Store the approved reach as a sorted set of action and object pairs with the grant.
2. **Lock rule.** No new isolation level, no retry and no new error. Each write of a grant, of a member add and of any other reach input runs in a transaction that takes the locks below in this order, and nothing takes them in another order, so no write can deadlock. One write skips a step and keeps the order: a revoke runs in `inControlTx` (through `inRevokingTx`), reads no installation state, and so takes lock 2 onward but not lock 1.
   1. The shared write lock and the read of the installation state (the first statement of every write transaction on main).
   2. The advisory lock of the scope @server (exclusive). Every write that changes a reach input takes it before its first write statement: the grants, the roles, the memberships, the principals and the groups of the installation, and the collections. The reach check reads the unit collection (the unit collection read of the reach function), so a collection membership and a grant on a collection are reach inputs. The writers in internal/store/postgres/access.go and internal/store/postgres/principals.go already take it. Ten writers do not: they run in `inFencedAuditedTx`, which takes the namespace row only. They are `DeleteCollection` (internal/store/postgres/collections.go:86, with its revokes at :322), `SetUnitCollection` (internal/store/postgres/collections.go:136), `purgeUnit` (internal/store/postgres/lifecycle.go:483, with `RevokeGrantsOnTarget` at :457 and the membership delete at :590), `RestoreStack` (internal/store/postgres/lifecycle.go:36) and `RestoreWorkspace` (internal/store/postgres/lifecycle.go:230), with the membership repair at :120 and :294; `CreateStackPlaced` (internal/store/postgres/postgres.go:454) and `CreateWorkspacePlaced` (internal/store/postgres/workspaces.go:55), which set the collection membership through `setUnitCollection`; `DeleteNamespacePrincipal` (internal/store/postgres/principals_namespace.go:72), which revokes grants and ends memberships through `endRecordTx`; and `CreateNamespacePrincipal` (internal/store/postgres/principals_namespace.go:22) and `UpdateNamespacePrincipal` (internal/store/postgres/principals_namespace.go:55), which write principals. Their signatures do not change. The rule has no exception: every writer of a reach input takes lock 2.

   The move keeps the audit entry. `inFencedAuditedTx` takes the entry by pointer and appends it after the writer function, and `DeleteCollection`, `RestoreStack`, `RestoreWorkspace` and the purge of a unit fill in the object ID and the changes inside that function. `inLockedFencedAuditedTx` takes the entry by value, so a direct swap drops these fields with no error. The change adds a pointer form, `inLockedFencedAuditedTxOf`, in internal/store/postgres/audit.go. It takes the same locks as `inLockedFencedAuditedTx` and appends the entry that the pointer holds after the writer function. Each moved writer whose function changes the entry uses it. The other six moved writers do not change the entry, and they may use either form. This change moves each to `inLockedFencedAuditedTx`, which takes lock 2 and then lock 3, the order that the grant writers use. `AddRemoval` writes the member removal counters only, not a membership, so it is not a reach input and stays as it is.
   3. For a grant inside a namespace, the row of the namespace (the fence), after lock 2.
   4. The cover reads, the write of the grant or of the membership, and the append of the audit entry, in the same transaction.

   PostgreSQL keeps READ COMMITTED. Each statement takes a new snapshot, so a writer that waited for lock 2 reads the commit of the writer that held it, and the audit sequence of the scope follows the commits. SQLite holds the write lock of the database for the transaction, so the same order holds. Both adapters run the same conformance cases.

   Serializable isolation is not used. A serializable transaction takes its snapshot at its first statement, which is lock 1 and comes before the wait for lock 2. After the wait, the cover reads see rows older than the commit that the writer waited for, the write conflicts with it and aborts, and the append of the audit entry reads a stale sequence and fails with a duplicate key (23505) on the audit entry. A retry cannot help while another writer commits during each wait. This is the failure of the first implementation of this change (the same rule as in the record of the host recovery and in the record of the gap-free sequences, which pin READ COMMITTED for the same reason).

   A write that waits for lock 2 ends with the error of its context when the context ends (the deadline of the request or the shutdown), stores nothing and appends no entry. No error of this change is new, and the HTTP answers are 403 and the existing ones.

## Store, backup and sweep

The approved reach is a column of the grant, so each adapter and the backup carry it. The writers of collections and of the lifecycle of a unit move to `inLockedFencedAuditedTx` in internal/store/postgres/collections.go and internal/store/postgres/lifecycle.go (see decision 2). The files internal/store/sqlite/migrations/0168_baseline.sql, internal/store/postgres/migrations/0168_baseline.sql, internal/store/sqlite/queries.sql, internal/store/postgres/queries.sql, internal/store/sqlite/access.go and internal/store/postgres/access.go write it in the transaction of the grant. pkg/backup/access_tables.go, pkg/backup/portable_tables.go, pkg/backup/devstrip_coverage_test.go, internal/store/sqlite/backup_columns.go and internal/store/postgres/backup.go put it in the backup and the restore. The conformance cases are in the NEW file pkg/store/storetest/cover_concurrent.go.

The backup and the restore name the column in each grants row. The grants rows that the tests of the store build by hand are in two helpers of pkg/store/storetest: namespacePrincipalGrantRow in pkg/store/storetest/restore_grants.go and DevGrantRow in pkg/store/storetest/devdata_rows.go. Each gets the key "approved_reach" with the empty text "" (an empty reach, the default of the column in both baselines). Nothing else in pkg/store/storetest and pkg/backup builds a grants row: the export of a store writes the column from the baseline, and the grants row of every other test goes through CreateGrant. Without the key, the stage of a backup refuses the row with `row of table "grants" has 14 members, want 15` (the backup reader builds it), which is the failure of TestRestoreConformance and TestDevDataConformance.

## Structure

An unexported coverProof type with a constructor that returns a value only when the caller reach covers the target reach. The grant and the member add take this type, so no write path skips the check.

## Risks

- The reach function can differ between paths. One shared function and one proof type prevent it.
- A concurrent write can change reach between check and write. The transaction rule prevents it and a test covers each case.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The store checks the proof and the fence in the write transaction and fails closed. | Write through the adapter with a missing proof. Expect refusal and no row. |
| service | The service builds the proof and refuses when cover fails. | Remove the check. The tests for a non-covering caller and for concurrent writes fail. |
| HTTP handler | The handler maps the sentinels to 403. | Send a refused grant and a refused member add. Expect 403. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Latency of the grant check | added time of at most 50 | milliseconds at the 95th percentile | one grant or member add on a principal with at most 100 grants |
| Write retries | 0 | retries | one write call of grant or member add, both adapters |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart LR
  subgraph Client[Untrusted client]
    C[Caller with access token]
  end
  subgraph Server[Server process]
    H[HTTP handler]
    S[Service with cover proof]
  end
  subgraph Store[Database]
    D[(Grants, memberships, audit)]
  end
  C --> H
  H --> S
  S --> D
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | boundary check | The handler validates the ID of the target with an allowlist. | Send a grant with a malformed target ID. Expect 400 and no row. |
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | encode or contain | The store uses placeholders only and writes the approved reach as a sorted set of typed pairs. | Send a target ID with SQL text. Expect 400 and no row change. |
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | limit | The request body has a size limit and the approved reach has a bound on its pairs. | Send an oversized grant body. Expect 413 and no row. |
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | authorize at point of use | The service builds the cover proof for the target at write time. | Send a grant from a non-covering caller. Expect 403 and no grant. |
| Untrusted client | E | A caller with a small reach gives a token right to a target with a larger reach and gains its reach. | fail closed | The store refuses a write with no proof and writes an audit entry. | Write through the adapter with no proof. Expect refusal and an audit entry. |
| Server process | T | A concurrent write changes reach between the check and the write. | boundary check | The service rejects a grant whose target or role is not in the current catalog before it opens the transaction. | Send a grant with an unknown role. Expect refusal before any write. |
| Server process | T | A concurrent write changes reach between the check and the write. | encode or contain | The check reads and the write use the same transaction handle, so no read leaves the transaction. | Run a grant and a revoke at the same time. Expect the check to see the revoke or the grant to fail. |
| Server process | T | A concurrent write changes reach between the check and the write. | limit | The check and the write run in one transaction that holds the advisory lock of the scope @server from before the cover reads to the commit. Each writer of a reach input takes that lock. | Run a concurrent grant and revoke on both adapters. Expect a refusal of the grant without cover. Remove the lock from one writer: the lock-wait test fails. |
| Server process | T | A concurrent write changes reach between the check and the write. | authorize at point of use | The service computes cover again inside the transaction, not from a value that the handler read. | Remove cover between the handler read and the write. Expect 403. |
| Server process | T | A concurrent write changes reach between the check and the write. | fail closed | A write that waits for the lock ends with the error of its context when the context ends. It stores no row and appends no entry. | Hold the lock on a second connection and run each writer with a short deadline. Expect the context error and no row. |

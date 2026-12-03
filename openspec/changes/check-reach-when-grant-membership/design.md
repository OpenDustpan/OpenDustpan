## Context

A grant and a member add are act-as paths. On main the reach check runs before the write transaction. This change moves the check into the transaction and stores the approved reach.

## Decisions

1. **Check inside the transaction.** Compute reach with the shared reach function. The grant and the member add compare cover in the write transaction. Store the approved reach as a sorted set of action and object pairs with the grant.
2. **Transaction rule.** PostgreSQL uses serializable isolation. SQLite serializes writers. On a serialization failure the service retries up to 3 times with no delay. After the third failure it returns 409 and asks the caller to retry. Both adapters run the same conformance test.

## Store, backup and sweep

The approved reach is a column of the grant, so each adapter and the backup carry it. The files internal/store/sqlite/migrations/0168_baseline.sql, internal/store/postgres/migrations/0168_baseline.sql, internal/store/sqlite/queries.sql, internal/store/postgres/queries.sql, internal/store/sqlite/access.go and internal/store/postgres/access.go write it in the transaction of the grant. pkg/backup/access_tables.go, pkg/backup/portable_tables.go, pkg/backup/devstrip_coverage_test.go, internal/store/sqlite/backup_columns.go and internal/store/postgres/backup.go put it in the backup and the restore. The conformance cases are in the NEW file pkg/store/storetest/cover_concurrent.go.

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
| HTTP handler | The handler maps the sentinels to 403 or 409. | Send a refused grant and a refused member add. Expect 403. |

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Latency of the grant check | added time of at most 50 | milliseconds at the 95th percentile | one grant or member add on a principal with at most 100 grants |
| Serialization retries | at most 3 | retries | one write call of grant or member add |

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
| Server process | T | A concurrent write changes reach between the check and the write. | limit | The check and the write run in one serializable transaction with at most 3 retries. | Run a concurrent grant and revoke on both adapters. Expect a refusal of the grant without cover. |
| Server process | T | A concurrent write changes reach between the check and the write. | authorize at point of use | The service computes cover again inside the transaction, not from a value that the handler read. | Remove cover between the handler read and the write. Expect 403. |
| Server process | T | A concurrent write changes reach between the check and the write. | fail closed | After the third serialization failure the service returns 409 and stores nothing. | Force 4 failures. Expect 409 and no row. |

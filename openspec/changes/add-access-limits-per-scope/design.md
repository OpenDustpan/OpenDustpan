## Context

The access limits of #906 are on main. This change adds grant expiry only: a nullable `expires_at_ms` column, the check of it in the authorizer, a leased sweep that ends expired grants, and the field in the API and the access review.

## Decisions

1. **Expiry as a nullable timestamp.** Store `expires_at_ms` as nullable Unix milliseconds on the grant row, in both baselines. Null means no expiry.
2. **The check does not wait for the sweep.** The authorizer configuration gets a clock field `Now` (NEW; nil means `time.Now`). `heldActions` and `reachGrants` drop each grant whose expiry (the NEW field `ExpiresAt`) is not after the clock, before the confinement of the grants and the limits. A grant at its exact expiry time gives no access.
3. **The sweep ends a grant with the revoke columns.** The sweep sets `revoked_at_ms = expires_at_ms` and `revoked_by` to the subject of the housekeeping principal of grant expiry. The row stays, so the history and the access review show the end time. The sweep deletes nothing.
4. **One leased sweep for each period.** The sweep is a durable job schedule like the claim sweep: one run for each period under the job lease, one store call for each namespace with the fence of that namespace, at most 500 grants for each run. Each run that ends at least one grant writes one audit entry with the count and the grant IDs.
5. **Bounds at create.** `expiresAt` must be later than the server time and at most 366 days after it. Each other value answers 400 with the grant body error. The bound is a named constant in `pkg/access` and shows in the docs page.
6. **The same column code for both adapters.** The read and the write of `expires_at_ms` (null to nil, milliseconds to UTC time) are in one shared file, `internal/store/codec/grants.go`, with `internal/store/codec/grants_test.go`. The two adapters call it.
7. **The sweep has its own principal, role and action.** The sweep runs as the housekeeping principal `housekeeping:grant-expiry` (NEW purpose `grant-expiry`, no namespace role). The role `housekeeping-grant-expiry` (NEW) holds only `server:expire-grants` (NEW, family operator) and no namespace action. The existing install step grants it on `@server`, with one audit entry. Before the store calls, the sweep asks the authorizer for `server:expire-grants` on `@server`, like the superseded sweep; on a denial it ends no grant and records the decision. So a revoke of that grant stops the sweep, and the principal has a stored grant that a person can list and revoke. An installation made before this change has no such grant; no tag shipped, so there is no upgrade path.

## Structure

The grant type and the grant input have the field `ExpiresAt *time.Time` on main, with every existing literal of those types and of the authorizer configuration; this change does not add it again. An unexported `liveGrants` (NEW) in `pkg/access/grant_expiry.go` is the one filter that the two authorizer paths call. A new small port `access.GrantExpirer` (NEW) in `pkg/access/grant_expirer.go` has one method, `ExpireGrants(ctx, fence namespace.Fence, now time.Time, limit int, e audit.Entry) ([]string, error)` (NEW). It ends the expired grants of one namespace in one transaction, checks the fence and writes the audit entry in the same transaction, and returns the IDs it ended. The existing grant store port and its fakes do not change. The adapters are in NEW files `internal/store/sqlite/grant_expiry.go` and `internal/store/postgres/grant_expiry.go`; the conformance suite is `accesstest.RunGrantExpiry` (NEW).

## Risks

- An expired grant stays in `GET .../grants` until the sweep ends it. The grant answer holds `expiresAt`, so a client can see it.
- A clock skew between server processes moves the end of access by the skew. The check uses the clock of the process that answers the call.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | The create route in `internal/api/server/access.go` rejects an `expiresAt` that is not RFC 3339, is not later than now, or is more than 366 days ahead, before the service call. | `internal/api/server/access_grant_expiry_test.go` `TestCreateGrantRejectsHostileExpiry`: past, now, 367 days, empty string, number, year 10000; each gets 400 and no grant. |
| service | `Service.Grant` checks the same bounds with the service clock. | `pkg/access/grant_expiry_test.go` `TestGrantRefusesExpiryOutOfBounds`: call the service directly with the same values; each gets the invalid-grant error and no store write. |
| authorizer | `liveGrants` drops a grant whose `ExpiresAt` is not after the clock, also when the store returns it. | `pkg/access/grant_expiry_test.go` `TestAuthorizerDropsExpiredGrant`: a store that returns an expired grant and an expiry equal to the clock; the check denies both. |
| sweep | The sweep asks the authorizer for `server:expire-grants` (NEW) on `@server` before it ends a grant. | `pkg/dustpan/grant_expiry_sweep_test.go` `TestGrantExpirySweep`: a principal without that action ends no grant. |
| store adapter | `ExpireGrants` (NEW) ends only rows with `expires_at_ms <= now` and `revoked_at_ms IS NULL` in the namespace of the fence, and refuses a stale fence. | `pkg/access/accesstest/grant_expiry.go` cases: a future grant stays, a revoked grant keeps its first end, a grant of another namespace stays, a stale fence ends nothing. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
admin->>server: POST grants with expiresAt
caller->>server: call after expiresAt
server->>authorizer: grants with clock
authorizer-->>caller: 403 access.denied
sweep->>store: ExpireGrants for each namespace
store-->>sweep: ended grant IDs and one audit entry
```

States and transitions after this change:

```mermaid
stateDiagram-v2
active --> expired_unswept: clock reaches expiresAt
expired_unswept --> ended: sweep sets revoked_at_ms to expiresAt
active --> ended: revoke
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| latency | 0 | added store reads | expiry check in the authorizer per request |
| throughput | 500 | grants ended | one sweep run |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
 subgraph Client[Client zone]
  C[Caller]
 end
 subgraph Server[Server zone]
  H[Handler] --> S[Service]
  A[Authorizer]
  W[Sweep]
 end
 subgraph Store[Store zone]
  DB[(SQL grants)]
 end
 C -->|HTTPS| H
 S --> DB
 A --> DB
 W --> DB
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Client to server | E | A caller sets an expiry far ahead to get a grant that looks short. | boundary check | Handler bound: later than now, at most 366 days. | `TestCreateGrantRejectsHostileExpiry` |
| Client to server | T | A malformed time string reaches the store or the log. | encode or contain | Strict decode to `time.Time`; the column holds an integer only. | `TestCreateGrantRejectsHostileExpiry` (empty string, number) |
| Server to store | E | An expired grant still gives access before the sweep. | fail closed | `liveGrants` on each check. | `TestAuthorizerDropsExpiredGrant` |
| Server to store | T | The sweep ends grants of the wrong namespace or a revoked grant again. | limit | Fence and `revoked_at_ms IS NULL` in the query; at most 500 for each run. | accesstest grant expiry cases |
| Server to store | R | A grant ends with no record. | authorize at point of use | Audit entry in the same transaction as the end. | accesstest case checks one audit entry with the IDs |

## Contract

**grant**

- Invariant: expiresAt is null or a UTC time in milliseconds
- Invariant: expired grant gives no access
- `expired-grant-denies`: pre: grant and server time present. Post: past expiresAt gives no allow.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| sweep, one namespace | store error or stale fence | Next run | No grant of that namespace ends; the check still denies them |
| sweep audit write | audit write fails | Next run | The transaction rolls back; no grant ends without its entry |

## Context

Self-service request path for milestone 6 step 1. Main has the domain of requests in `internal/selfservice`, the quota port in `internal/quota`, and the blueprint routes. Task 2.1 of this change adds the SQL store for requests. The later tasks add the request service, the unit adapters and the request routes.

## Decisions

1. **Use the domain on main.** The change adds no package under `pkg/`. The request service is `internal/selfservicesvc/requests.go`. It uses the types and ports of `internal/selfservice` (`ports.go:19`, `:170`, `:181`, `:299`) and the quota port of `internal/quota` (`counter.go:86`, `:120`).
2. **One SQL store for requests.** Each dialect gets tables for the requests and the revisions in its one schema file. The adapter of `selfservice.Store` writes the request, the revision, the unit, the quota and the start operation in one transaction, as `ports.go:20-46` states. It runs `selfservicetest.Run`. The section "Contract" gives the tables.
3. **Inputs checked at the boundary.** The handler reads at most `MaxDocumentBytes` of document (`document.go:21`). `ParseDocument` refuses unknown fields. The service runs `CheckAnswers` (`check.go:90`) against the pinned blueprint version. A failure answers 422 with each failure of the `CheckError`.
4. **Quota in the submit transaction.** The service builds the `QuotaWrite` (`request.go:149`) from the quota rules of the blueprint version. The store reserves, then records, through the `quota.Tx` of its transaction. A `quota.ExceededError` becomes a failure with the code `quota` and answers 422.
5. **The unit before the job.** The durable operation `self-service.start` (`request.go:199`) provisions the unit through `UnitProvisioner`, then starts the job through `job.Service` with `StartRequestFor` (`request.go:235`). Its start key is the revision key, so a retry gives one unit and one job.
6. **Settle or release.** The durable operation `self-service.quota` (`request.go:208`) settles the reservation of an applied create and releases the reservation of another terminal create.
7. **Idempotent submit.** The submit route requires Idempotency-Key. The same key and body return the same revision. The same key and another body answer 409 with `request.idempotency-key-reused`.
8. **Error codes.** NEW codes in `internal/errcode/catalog_selfservice.go`: `self-service.check-failed` (422), `self-service.request-in-flight` (409) and `self-service.request-not-found` (404). A missing blueprint keeps `self-service.blueprint-not-found` (`catalog_selfservice.go:8`).

## Contract

The tables of each dialect. A time is Unix milliseconds. `text` is TEXT in both dialects. `integer` is INTEGER in SQLite and `bigint` in PostgreSQL. Each column is NOT NULL.

`self_service_requests`:

| Column | Type | Meaning |
| --- | --- | --- |
| `id` | text | Primary key: `req-` and 1 to 64 lowercase letters and digits |
| `namespace_id` | text | Foreign key to `namespaces (id)` |
| `blueprint`, `name` | text | The reference of the request in the namespace |
| `home_json` | text | The home, as JSON |
| `ensure` | text | Empty before the first applied revision, else `present` or `absent` |
| `unit_name` | text | The unit name of the first submit. It never changes. |
| `unit_tool`, `unit_id` | text | The unit by its stable ID. Both are empty before the unit exists. |
| `quota_scopes_json` | text | The scopes of the quota keys, as a JSON list. The namespace, the blueprint and the kind `units` come from the request. |
| `last_revision` | integer | The number of the last revision, from 1 |
| `applied_revision` | integer | The number of the last applied revision, or 0. At most `last_revision`. |
| `version` | integer | Grows on each write, from 1 |
| `created_at_ms`, `updated_at_ms` | integer | Times |

Keys and indexes: UNIQUE (`namespace_id`, `blueprint`, `name`). Index `self_service_requests_namespace_id` on (`namespace_id`, `id`). Unique index `self_service_requests_unit` on (`unit_id`) where `unit_id` is not empty, so one request owns a unit.

CHECK constraints: `ensure` is empty, `present` or `absent`. `last_revision` and `version` are at least 1. `applied_revision` is 0 to `last_revision`. `unit_tool` and `unit_id` are both empty or both set.

`self_service_revisions`:

| Column | Type | Meaning |
| --- | --- | --- |
| `request_id`, `number` | text, integer | Primary key. `request_id` is a foreign key to `self_service_requests (id)`. The namespace comes from the request. |
| `origin` | text | `api` or `git` |
| `state` | text | One of the 12 states of `selfservice.RevisionState` |
| `operation` | text | `create`, `update`, `destroy` or `none` |
| `blueprint_version` | integer | The pinned version, equal to the pin of the document |
| `git_commit` | text | The commit of a revision from git, else empty |
| `job_id`, `job_version` | text, integer | The job, or empty and 0 |
| `submitted_by`, `agent`, `reason` | text | History text |
| `reservation_id` | text | The quota reservation, or empty |
| `deadline_at_ms` | integer | The deadline |
| `document_json` | text | The document, at most 64 KiB |
| `record_json` | text | The break glass, the combined decision, the engine decisions, the failures and the quota usage, as JSON, at most 1 MiB |
| `created_at_ms`, `updated_at_ms` | integer | Times |

Indexes: unique index `self_service_revisions_in_flight` on (`request_id`) for the states that are not terminal, so a request has one revision in flight. Index `self_service_revisions_reservation` on (`reservation_id`) where it is not empty.

CHECK constraints: `origin`, `state` and `operation` have one of their values. `number` and `blueprint_version` are at least 1. `job_version` is at least 0.

Byte limits, which the store checks on each write and each read:

| Value | Limit |
| --- | --- |
| Unit ID, commit, job ID, submitter, agent, reservation ID, and each quota scope | 64 KiB |
| `reason` | 64 KiB. The store keeps the start of a longer reason, with the mark ` [cut]` (`selfservice.ClipReason`). A refusal would keep the revision in flight. |
| `home_json` | 16 KiB |
| `quota_scopes_json` | 64 KiB |
| `document_json` | 64 KiB (`MaxDocumentBytes`) |
| `record_json` | 1 MiB |

The store. `S` is `*sql.Tx` in SQLite and `pgx.Tx` in PostgreSQL:

```go
type SelfServiceUnits func(tx S) selfservice.UnitTx

func (s *Store) SelfServiceRequests(units SelfServiceUnits) selfservicestore.RequestStore
```

Both dialects use one set of rules in `internal/store/selfservicestore`. Each dialect gives it the transactions and the SQL:

```go
// RequestRunner opens the transactions. Write checks the installation state and
// the fence first, and the writes of one namespace run one at a time.
type RequestRunner interface {
	Write(ctx context.Context, fence namespace.Fence, fn func(RequestTx) error) error
	Read(ctx context.Context, fn func(RequestTx) error) error
}

// RequestTx is one transaction on both tables.
type RequestTx interface {
	RequestReader   // Now, Request, RequestOfUnit, Requests, Revision, CountRequests, CountInFlight
	ReferenceReader // ReservationUsed, VersionExists, UnitExists
	RequestWriter   // InsertRequest, UpdateRequest, InsertRevision, UpdateRevision, Quota, Provision, Start, Append
}

// ListQuery is a checked ListFilter. An empty field selects each request.
type ListQuery struct {
	Namespace, Blueprint, UnitID, After string
	States                              []string
	Limit                               int64
}
```

`Extend` of the port takes audit entries, as `Submit` and `Change` do:

```go
Extend(ctx context.Context, d DeadlineChange, fence namespace.Fence, e []audit.Entry) (Revision, error)
```

`RequestStore` implements `selfservice.Store` (`internal/selfservice/ports.go:19`) with the errors that the port documents. It also returns:

- `namespace.ErrFenced` for a stale fence, and for a request, a unit or a state version in another namespace than the fence.
- `audit.ErrInvalidEntry` for a `Submit`, a `Change` or an `Extend` with no audit entry, with an entry that fails `Entry.Validate`, or with an entry of another namespace than the fence.
- `selfservicestore.ErrNoUnitWriter`, which wraps `selfservice.ErrInvalid`, for a submit with a `Provision` on a store with a nil `SelfServiceUnits`.
- `selfservice.ErrInvalid` for a decision to deny, a blueprint version that does not exist, a home or a unit name that differs from the stored request, a unit that the inventory does not have, and a unit that replaces a unit that exists.
- `selfservice.ErrInvalid` for a reservation of a revision that is not a create, and for a create whose reservation does not have exactly the keys of `Request.QuotaKeys`.
- `selfservice.ErrInvalid` for an `Extend` of a revision that is not `ExtendDue` at the time of the database.
- `durable.ErrFinished` for a write whose durable operation already ended (see "Restore").

- `selfservice.ErrLimit` for a submit above `MaxRequests` or `MaxInFlight` of a namespace (`internal/selfservice/selfservice.go:103`), and for a text or a JSON value above its limit.
- `selfservice.ErrInvalid` for a `ListFilter` with a limit outside 0 to 1000 or an unknown state. The limit 0 gives 100 requests.
- `quota.ErrConflict` for a new reservation that a revision holds, that ended, or that ends at another time.
- `selfservice.ErrTransition` for a `Change` to `superseded`. Only a submit from git supersedes a revision.
- `selfservicestore.ErrCorruptRequest` for a stored row that fails its checks.

A create that a revision with another operation supersedes starts its `self-service.quota` operation. The unit and the reservation of a create that a create supersedes go to the new revision.

Both tables are in the backup, after `self_service_blueprint_versions`. The check of a staged backup also refuses:

- a request whose last revision does not exist, or whose applied revision does not exist or is not `applied`.
- a revision whose reservation, blueprint version or request does not exist.

### Restore

A restore brings back the requests and the revisions of the backup, and keeps the durable operations (ADR 100 decision 13). So a request of the backup can meet an operation that ended after the backup:

- The next submit has the start key `<request ID>/<number>` of a revision that the restore removed.
- The end of a create has the start key `<request ID>/<number>/quota` of an end that the restore removed.

The store does not take an operation that ended for the start of a write. The write fails with `durable.ErrFinished`, and changes nothing. An operation that did not end stays, and serves the restored revision.

ADR 100 decision 13 and ADR 198 decision 5 say how a restored job and a restored change order end: with the reason `restored`, and with no second start. They do not say it for a request. See "Open questions" of the proposal.

## Structure

The service is an unexported type `requests` that only `NewRequests` builds. The constructor refuses a nil store, blueprint store, quota counter, job service, provisioner, authorizer or clock. Only the constructor makes a valid service.

## Risks

- A schema change between blueprint versions. Each revision pins its blueprint version.
- Count drift between the counter and the inventory. The reconcile schedule of ADR 115 decision 9 sets the settled count from the inventory.
- A reservation with no expire schedule. It still stops counting at its end time, because `quota.Counter.Usage` counts only open reservations whose end time is after the time of the check.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| HTTP handler | Body limit, strict decode, and the actions `self-service:request` and `self-service:read` on the namespace | A document above 64 KiB gives 413. A token without the action gets 403 and an audit entry. |
| service | `CheckAnswers` against the pinned version, and an authorization check of the action before any store write | An unknown input sent directly to the service gives a `CheckError` and no store write. |
| port adapter | The store refuses a revision with no deadline, a unit that another request owns and a start key whose operation ended, and checks the fence in its transaction | A submit with a stale fence or a foreign unit name writes nothing. |
| port adapter, read | The store decodes each row strictly and applies the rules of the document, the decision and the names again. The check of a staged backup calls the same functions. | A changed row gives `selfservicestore.ErrCorruptRequest`, and a restore of it gives `backup.ErrCorrupt`. |

## Diagrams

After this change:

```mermaid
sequenceDiagram
Developer->>API: POST request
API->>Service: submit
Service->>Store: submit with quota write
Store->>Quota: reserve and record
Durable->>Provisioner: make unit
Durable->>JobService: start job
Runner->>Unit: apply
Durable->>Quota: settle or release
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| validation correctness | 100 | percent of bad inputs refused with the named input | request submit |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
subgraph Outside
C[Client]
end
subgraph Server
A[API]
S[Request service]
D[Store]
Q[Quota]
end
subgraph Runners
R[Runner]
end
C --> A
A --> S
S --> D
D --> Q
S --> R
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| API ingress | T | Hostile inputs in a request | boundary check | Strict decode and `CheckAnswers` | An extra input gives 422 and no unit |
| API ingress | D | Large request body | limit | `MaxDocumentBytes` body limit | A body above the limit gives 413 |
| API ingress | E | Request without the grant | authorize at point of use | Action check at each route and in the service | The server denies a token without the action and writes an audit entry |
| API ingress | I | Blueprint of another namespace | fail closed | Unknown blueprint gives 404 | A blueprint of another namespace gives 404 |
| Runner | T | Hostile answers in the render | encode or contain | The render adapters write answers as data | Shell and template markers stay data |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Provision then start job | Unit made but job start fails | The durable operation retries with the same start key | One unit and one job. The reservation stays until settle, release or its end time. |
| Submit | Quota exceeded | The client changes the answers or waits | No request, no revision, no unit and no reservation |

## Change impact (checked on main)

- `pkg/dustpan/selfservice.go` and `pkg/dustpan/builtin_stores.go` wire the new store and routes.
- `internal/store/sqlite/migrations/0168_baseline.sql` and `internal/store/postgres/migrations/0168_baseline.sql` get the new tables. No tag shipped, so no new migration file.
- `internal/servertest/servertest.go:859` adds the request store next to the blueprint store.
- `docs/reference/self-service-api.md` lists the new routes.

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407 decision 5): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the sentinel `runner.ErrPoolRequired`, which is on main. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the code `runner.pool-required`, which is on main in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`self-service`). This change reuses the sentinel and the code.
- **Why this code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request, before any write. If the last pool goes away after the check, the existing failure path of the job start applies. When no pool exists, that failure path writes an audit entry with the code `runner.pool-required` and leaves no queued job.

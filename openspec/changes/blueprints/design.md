## Context

Self-service request path for milestone 6 step 1. Main has the domain of requests in `internal/selfservice`, the quota port in `internal/quota`, and the blueprint routes. Main has no SQL store for requests, no request service, no unit adapters and no request routes. This change adds them.

## Decisions

1. **Use the domain on main.** The change adds no package under `pkg/`. The request service is `internal/selfservicesvc/requests.go`. It uses the types and ports of `internal/selfservice` (`ports.go:19`, `:170`, `:181`, `:299`) and the quota port of `internal/quota` (`counter.go:86`, `:120`).
2. **One SQL store for requests.** Each dialect gets tables for the requests and the revisions in its one schema file. The adapter of `selfservice.Store` writes the request, the revision, the unit, the quota and the start operation in one transaction, as `ports.go:20-46` states. It runs `selfservicetest.Run`.
3. **Inputs checked at the boundary.** The handler reads at most `MaxDocumentBytes` of document (`document.go:21`). `ParseDocument` refuses unknown fields. The service runs `CheckAnswers` (`check.go:90`) against the pinned blueprint version. A failure answers 422 with each failure of the `CheckError`.
4. **Quota in the submit transaction.** The service builds the `QuotaWrite` (`request.go:149`) from the quota rules of the blueprint version. The store reserves, then records, through the `quota.Tx` of its transaction. A `quota.ExceededError` becomes a failure with the code `quota` and answers 422.
5. **The unit before the job.** The durable operation `self-service.start` (`request.go:199`) provisions the unit through `UnitProvisioner`, then starts the job through `job.Service` with `StartRequestFor` (`request.go:235`). Its start key is the revision key, so a retry gives one unit and one job.
6. **Settle or release.** The durable operation `self-service.quota` (`request.go:208`) settles the reservation of an applied create and releases the reservation of another terminal create.
7. **Idempotent submit.** The submit route requires Idempotency-Key. The same key and body return the same revision. The same key and another body answer 409 with `request.idempotency-key-reused`.
8. **Error codes.** NEW codes in `internal/errcode/catalog_selfservice.go`: `self-service.check-failed` (422), `self-service.request-in-flight` (409) and `self-service.request-not-found` (404). A missing blueprint keeps `self-service.blueprint-not-found` (`catalog_selfservice.go:8`).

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
| port adapter | The store refuses a revision with no deadline and a unit that another request owns, and checks the fence in its transaction | A submit with a stale fence or a foreign unit name writes nothing. |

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
- `internal/servertest/servertest.go:856` adds the request store next to the blueprint store.
- `docs/reference/self-service-api.md` lists the new routes.

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407, open in another pull request): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`self-service`). The first change that lands adds the sentinel and the code. Each later change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request, before any write. If the last pool goes away after the check, the existing failure path of the job start applies. When no pool exists, that failure path writes an audit entry with the code `runner.pool-required` and leaves no queued job.

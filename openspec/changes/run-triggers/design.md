## Context

Main already stores trigger rows, serves the trigger routes, has the trigger error codes, the guide and the e2e file. This change adds declared actions, audit entries, plan-only enforcement, the save-time cycle check and the read fields.

## Decisions

1. **Service checks before write.** Validate shape, limits and same-namespace rule in the service before write. Serialize follows saves per namespace.
2. **Plan-only start port.** The start path calls only the plan-only port of the job service. It never passes an apply operation.

## Structure

An unexported trigger service type is built only by its constructor, which takes a plan-only Starter interface and a fenced store.

## Risks

- A caller bypasses the plan-only port.
- Two saves at the same time skip the cycle check.

## Diagrams

Today: `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` on main (from the route table and the handler body, route row internal/api/triggers/routes.go:93, handler internal/api/triggers/serve.go:123).

```mermaid
sequenceDiagram
participant C as Client
participant R as GET route
participant H as listTriggers
participant AZ as Authorizer
participant Fmanager as manager
C->>R: GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers
R->>AZ: no action (ScopeAuthorized)
R->>H: listTriggers
H->>Fmanager: List
H-->>C: answer
```

After this change:

```mermaid
sequenceDiagram
Client->>Server: fire trigger
Server->>Server: start plan job
```

New imports of this change (each one allowed by the module rules):

- `internal/api/triggers` imports `pkg/trigger`

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> saved
saved --> fired
fired --> saved
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| Trigger save latency including the cycle check | 200 | milliseconds at the 95th percentile | one namespace with up to 20 triggers on each unit |

## Threat model

Data flow and trust boundaries:

```mermaid
flowchart TB
C[Developer] -->|TLS with access token| H[Trigger handler]
H --> S[Trigger service]
S --> J[Job service]
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| TLS then server | E | A trigger start requests an apply. | limit | The starter allows the plan operation only. | Request an apply through the starter; it refuses. |

## Contracts

**trigger**

- Invariant: A trigger start requests the plan operation only.
- `Fire`: pre: The trigger exists and is enabled.. Post: A plan job starts through the job service..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Fire trigger | Job service refuses the plan start | Return the refusal to the caller. | trigger saved, no job started |

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407, open in another pull request): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`run-triggers`). The first change that lands adds the sentinel and the code. Each later change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request that sets up the feature. It runs again when the work is due, because a person can delete the last pool after the setup. A due check starts no job and writes an audit entry with the code.

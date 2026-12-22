## Context

Final state versions exist in the job store. Dispatcher.Upstream fans out to followers of the source unit.

## Decisions

1. **One verified version, one plan per follower.** Upstream verifies the final version, then starts one plan per follows trigger with when applied, with an idempotency key per trigger and version. A refusal for one trigger is recorded and does not stop others.
2. **Grant check at each read.** The job carries the trigger ID. For a plan that a person started, the read handler resolves the last saver by stable ID and checks the current grants of the saver and of the caller. For an automatic plan it checks only the run-as principal of the trigger, never the saver (ADR 369 decision 7), and it still refuses the read, because nothing proves the start yet. Deny on a missing, deleted or disabled principal. The check fails closed: a job that the namespace service started without a trigger reference (a schedule or forge job) gets no grants for a shared output of another unit and the hidden 404 answer. The audit entry of a refusal names the cause class, so an operator can tell a saver that is gone from a lost grant and from a store error.
3. **Newer version wins.** An older version returns ErrVersionMismatch. A skipped version gets no backfill; a manual fire starts it.

## Structure

Unexported type followsKey with a constructor that takes the trigger ID and the checked version ID and yields the idempotency key. The trigger keeps the saver by stable ID (LastSaverID).

## Risks

- A missed event leaves a follower behind until a manual fire.
- A stored row that no longer validates must start nothing.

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
participant P as final version write
participant D as Dispatcher.Upstream
participant J as job service
P->>D: final state version event
D->>D: verify final version
D->>J: start one plan per follows trigger
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/trigger/triggertest]
P2[pkg/outputshare/outputsharetest]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| reliability | 0 | extra plan jobs per duplicate version event | follows trigger fan-out |

## Threat model

Data flow and trust boundaries:

```mermaid
Upstream event -> Dispatcher.Upstream -> job service plan start -> source output read with saver check.
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| State-version write and fire route to Dispatcher.Upstream | T | A hostile event or row starts a plan or reads an output without permission. | boundary check | Reject version IDs outside the allowed bytes and versions that are not final. | Send path characters and an older version; each is refused. |
| State-version write and fire route to Dispatcher.Upstream | T | A hostile event or row starts a plan or reads an output without permission. | limit | One idempotency key per trigger and version. | Replay a concurrent duplicate; one plan per follower exists. |
| State-version write and fire route to Dispatcher.Upstream | T | A hostile event or row starts a plan or reads an output without permission. | authorize at point of use | Check the last saver grants at each output read. | Read after the saver loses unit:read-outputs; denied. |
| State-version write and fire route to Dispatcher.Upstream | T | A hostile event or row starts a plan or reads an output without permission. | fail closed | Deny on missing, deleted or disabled saver. | Read after the saver is disabled; denied. |

## Contracts

**Trigger**

- Invariant: A follows trigger names one source unit in the same namespace.
- Invariant: when is applied in this slice.
- Invariant: LastSaverID names the principal that saved the trigger last.
- `Dispatcher.Upstream`: pre: The event carries a valid version ID of a final state version.. Post: One plan per matching follows trigger and version.; A duplicate event starts nothing new..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Fan-out | The sender retries the event after a crash. | Replay the same idempotency key. | One plan per follower for the version. |
| Job start | The job service refuses one follower. | Record the error; a manual fire retries it. | Other followers run. |
| Source output read | The last saver is missing or disabled. | No retry; deny and audit. | The plan runs without the source output. |

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407, open in another pull request): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`run-triggers`). The first change that lands adds the sentinel and the code. Each later change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request that sets up the feature. It runs again when the work is due, because a person can delete the last pool after the setup. A due check starts no job and writes an audit entry with the code.

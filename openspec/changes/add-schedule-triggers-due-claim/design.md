## Context

Several server processes share one store. A double start in one period must be impossible by structure, and missed slots after an outage collapse into one run. Dispatcher.Scheduled exists with a harness; this change adds the slot check. The cron package is new work of this change.

## Decisions

1. **One conditional claim with a lease owns the slot.** ClaimDue is one conditional store update that claims one slot with a 2 minute lease. A successful start advances the next slot to Next of the claimed slot. A failed start lets the lease expire, and the slot returns to due.
2. **Extend Dispatcher.Scheduled with slot and read checks.** It checks the slot against cron Next before the claim and returns ErrInvalid for a foreign slot. It checks the stored grants of the run-as principal of the trigger and refuses the start when the check fails. It pauses the trigger after 5 consecutive start failures and sends a notification. The durable schedule trigger.schedule ticks each minute with the tick time as the single time source.
3. **Add the cron package.** The package holds the parser, Next, presets and spread. Save refuses a gap below one hour and an expression that never runs.

## Structure

An unexported claimed-slot type in the trigger store adapter. Only its constructor makes a value, and the constructor checks the slot with cron Next before the update.

## Risks

- Two instances claim one slot if the update is not atomic.
- A burst of catch-up runs if missed slots do not collapse.
- A foreign slot starts a job if the slot check is skipped.

## Diagrams

Today: `POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` on main (from the route table and the handler body, route row internal/api/triggers/routes.go:97, handler internal/api/triggers/serve.go:171).

```mermaid
sequenceDiagram
participant C as Client
participant R as POST route
participant H as createTrigger
participant AZ as Authorizer
participant Fmanager as manager
C->>R: POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers
R->>AZ: no action (ScopeAuthorized)
R->>H: createTrigger
H->>Fmanager: Create
H-->>C: answer
```

After this change:

```mermaid
sequenceDiagram
tick->>Dispatcher: Scheduled(slot)
Dispatcher->>Store: ClaimDue(slot)
Store-->>Dispatcher: claimed
Dispatcher->>Jobs: start plan
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[internal/api/triggers]
P2[pkg/trigger/triggertest]
P3[pkg/trigger]
P4[pkg/durable]
P1 --> P3
P2 --> P3
```

New imports of this change (each one allowed by the module rules):

- `internal/api/triggers` imports `pkg/trigger`

States on main in the touched packages:

```mermaid
stateDiagram-v2
pending
running
succeeded
failed
canceled
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> due
due --> claimed: ClaimDue
claimed --> started: start advances slot
claimed --> due: lease expiry
claimed --> paused: 5 failures
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| reliability | 1 | plan job per period | one schedule trigger across two server processes |
| recovery | 1 | catch-up job | one trigger after an outage |
| timeliness | 1 | tick per minute | trigger.schedule |

## Threat model

Data flow and trust boundaries:

```mermaid
Tick -> Dispatcher.Scheduled -> trigger.Store ClaimDue -> job service; the attacker controls the slot and the saved frequency.
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| API and tick input | T | A caller forces extra runs with a foreign slot or a sub-hour frequency. | boundary check | Save allows presets and 5-field UTC cron, and refuses sub-hour and never-run. | Save lists and steps below one hour; each is refused. |
| API and tick input | T | A caller forces extra runs with a foreign slot or a sub-hour frequency. | encode or contain | ClaimDue checks the slot with Next and uses placeholders. | Send a non-slot value straight to ClaimDue; it claims nothing. |
| API and tick input | T | A caller forces extra runs with a foreign slot or a sub-hour frequency. | authorize at point of use | The tick checks the stored grants of the run-as principal. | Tick with a revoked grant; nothing starts and a record is written. |

## Contracts

**trigger**

- Invariant: One slot of one trigger starts at most one plan job.
- Invariant: Missed slots collapse to the latest slot.
- Invariant: The trigger holds the stable unit ID.
- `ClaimDue`: pre: The trigger exists and is enabled.; The slot is UTC milliseconds.. Post: One caller holds the slot.; A foreign slot claims nothing and returns invalid..
- `Scheduled`: pre: The slot passes the Next check.. Post: A held claim starts one plan job with source kind schedule.; A refused start writes a record..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| ClaimDue | Two instances claim one slot. | The loser starts nothing. | One claim, one job. |
| Start | The instance stops after the claim. | The lease expires after 2 minutes and the next tick retries. | The slot is due again with a record. |
| Tick | An outage misses periods. | The tick claims the latest missed slot only. | One catch-up job. |

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407, open in another pull request): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`schedule-triggers`). The first change that lands adds the sentinel and the code. Each later change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request that sets up the feature. It runs again when the work is due, because a person can delete the last pool after the setup. A due check starts no job and writes an audit entry with the code.

## Context

Inventory shows per-unit states from several writers. This change adds the job-model writes and the stack-package write of failed, each in the transaction of its own write with the fence. The states slice owns the states field, the filter and the badge order.

## Decisions

1. **One stored fact per unit per state kind in the writer transaction.** Store one row per unit stable ID per state kind with unit ID, state kind, change identity, server end time and since time. Each domain service calls a shared store helper WriteUnitStatesInTx inside its own transaction with the fence checked there, so pkg/stack never imports pkg/inventory. A fence failure rolls back the whole transaction.
2. **End-time ordering with defined change identity and fail-closed disagreement.** For a Pulumi job the job end and the update end carry the same job ID; for a CLI update outside a job the identity is the update ID; for other jobs it is the job ID. Server time at write is the end time. On tie the greater identity wins. When two ends of one identity disagree, failed stays until a later identity with success clears it. Cancelled, timed out, lost-claim, superseded, rejected and denied ends clear live states and leave failed unchanged. Reconcile runs at start and on namespace takeover under the fence in one transaction against the live claim table.

3. **The waits read the job rows.** Queued and awaiting-approval have no state row. The job row is the stored fact: its state and `state_changed_at_ms`, written with the fence in the transaction of each job change. The inventory reads (ListUnits, GetUnit and QueryUnits) group the open jobs of the namespace by unit ID and take the oldest transition time of each wait. The state filter of QueryUnits joins locked, queued and awaiting-approval with OR in the statement, before the page limit, so a page never loses a match.
5. **Running reads the live claim.** Running has no state row and no reconcile. The job read joins the current operation of each running job and counts it only when four checks hold: the job is running, the operation is running, the claim has an owner, and the claim expiry is later than the clock of the database. The start key binds the operation to the job and its current phase in the format of `job.PhaseKey`. Each check stops a stale running state alone. The namespace binding of the operation is transitive: the start key binds it to the job row, and decision 4 binds the job row to the namespace of the unit.
4. **Two namespace layers on the job read.** A job row names its unit by the unit ID only, and `jobs.unit_id` has no foreign key. The SQL layer keeps the jobs of the namespace of the unit: the subquery filters on the namespace ID of the read (namespace reads only), and the join binds the job group to the namespace ID of the unit. Under the outer namespace filter the two SQL guards are the same predicate, so they count as one layer. The second layer is in the store adapter: the statement also selects the namespace ID of the job group and of the unit, and the adapter refuses a row where they differ with `inventory.ErrForeignJob` and returns no entry. GetUnit names no namespace, so its SQL layer is the join alone.

## Structure

Unexported unit state writer with constructor that takes the store, clock and fence reader; only the constructor makes valid state rows and each write method checks the fence before the upsert.

## Risks

- Two writers of failed can disagree on success; the fail-closed rule keeps failed until a later success clears it.
- A stale plan can keep apply-needed; supersede, expiry and invalid-plan clears bound its life.

## Diagrams

After this change:

```mermaid
sequenceDiagram
participant J as Job change
participant S as Store tx with fence
participant R as States slice
J->>S: job change plus state row in one transaction
S->>R: read stored facts for unit list
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/stack]
P2[pkg/inventory]
P1 --> P2
```

States on main in the touched packages:

```mermaid
stateDiagram-v2
latest
running
succeeded
failed
cancelled
in_sync
queued
locked
awaiting_approval
apply_needed
drifted
unknown
```

States and transitions after this change:

```mermaid
stateDiagram-v2
[*] --> queued
queued --> running
running --> awaiting-approval
awaiting-approval --> running
queued --> [*]
running --> [*]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| durability | 0 | lost state rows per committed job change | state rows written with each job change |
| correctness | 100 | percent of reads that show the end with the latest server end time | failed row under out-of-order ends |

## Threat model

Data flow and trust boundaries:

```mermaid
Job API and tool APIs write state rows; inventory reads them under unit:read.
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| API to store | T | A caller writes or reads the states of a unit in another namespace or after failover. | authorize at point of use | Handler checks unit:read on each unit before showing states. | Caller without the grant reads the unit list and gets no states. |
| API to store | T | A caller writes or reads the states of a unit in another namespace or after failover. | fail closed | Store checks namespace.Fence in the same transaction as the state write. | Write with a stale failover version rolls back with no row kept. |
| Restored rows to store | I | A job row of another namespace names the unit ID of a unit, and its wait shows on that unit. | check at the boundary (SQL) | The job subquery keeps the jobs of the namespace of the read; the join binds the job group to the namespace ID of the unit. | Conformance case "a job row of another namespace that names the unit shows no state" on both stores: ListUnits, GetUnit, QueryUnits and the state filter. |
| Restored rows to store | I | A job row of another namespace names the unit ID of a unit, and its wait shows on that unit. | fail closed (adapter) | The adapter refuses a row whose job namespace ID differs from the unit namespace ID with ErrForeignJob and no entry. | TestInventoryEntryRefusesForeignJobGroup on both stores sends the hostile row straight to the check. |
| Restored rows to store | T | A restored operation row or job row keeps running on a unit after its claim ended. | check at the boundary (SQL) | Running needs a running job, a running operation, a claim owner and an unexpired claim. | Conformance cases "running needs a claim owner", "running needs a running operation" and "running needs a running job", and the expiry steps of "QueryUnits requires a live phase claim for running", on both stores. |
| Restored rows to store | T | A job row names the live operation of another job, and the unit shows running. | check at the boundary (SQL) | The start key of the operation must be the phase key of the job and its current phase. | Conformance case "running needs the operation of the job and its phase" on both stores. |

## Contracts

**UnitStates**

- Invariant: One stored row per unit per state kind for running, queued, awaiting-approval, failed and apply-needed.
- Invariant: Only the named writer writes its kinds, in the transaction of its own write with the fence.
- Invariant: Only a later sort key overwrites the failed row.
- `set-failed-on-failed-change`: pre: End belongs to an apply or destroy job or a Pulumi update of kind update, destroy or import.. Post: Failed row holds the change identity and server end time of the latest ended change..
- `clear-failed-on-later-change`: pre: Later change identity has a greater server end time or a greater identity on tie.. Post: Failed row cleared when a later change identity ends with success..
- `fence-failure-rolls-back`: pre: Fence check fails in the transaction.. Post: No job change and no state row kept..

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Job change with state write | Fence check fails after failover. | Caller retries the job change after reading the new primary; no state row is kept. | Transaction rolled back; no job change and no state write. |
| Show running | Server restarts or a claim lapses while a job row stays running. | No retry: running reads the live claim at each read, so nothing is left to reconcile. | Running shows again only when a runner takes the phase over with a new live claim. |

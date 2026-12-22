## Context

Inventory shows per-unit states from several writers. This change adds the job-model writes and the stack-package write of failed, each in the transaction of its own write with the fence. The states slice owns the states field, the filter and the badge order.

## Decisions

1. **Store one failed result per live namespace ID and unit ID.** Both writers keep the winning change identity, end millisecond and failure bit, even on success. A success hides the badge and keeps older failures out. There is no acknowledge action.
2. **Combine ends before comparing changes.** For one identity take the greatest eligible end time and the OR of failures independently. Across identities take the greatest tuple of end millisecond, raw ID in unsigned byte order and source (job above standalone update for identical bytes). Use the winning millisecond for `since`. These ordering details are agent decisions. They avoid database collation differences and give the same answer on replay.
3. **The waits read the job rows.** Queued and awaiting-approval have no state row. The job row is the stored fact: its state and `state_changed_at_ms`, written with the fence in the transaction of each job change. The inventory reads (ListUnits, GetUnit and QueryUnits) group the open jobs of the namespace by unit ID and take the oldest transition time of each wait. The state filter of QueryUnits joins locked, queued and awaiting-approval with OR in the statement, before the page limit, so a page never loses a match.
5. **Running reads the live claim.** Running has no state row and no reconcile. The job read joins the current operation of each running job and counts it only when four checks hold: the job is running, the operation is running, the claim has an owner, and the claim expiry is later than the clock of the database. The start key binds the operation to the job and its current phase in the format of `job.PhaseKey`. Each check stops a stale running state alone. The namespace binding of the operation is transitive: the start key binds it to the job row, and decision 4 binds the job row to the namespace of the unit.
4. **Two namespace layers on the job read.** A job row names its unit by the unit ID only, and `jobs.unit_id` has no foreign key. The SQL layer keeps the jobs of the namespace of the unit: the subquery filters on the namespace ID of the read (namespace reads only), and the join binds the job group to the namespace ID of the unit. Under the outer namespace filter the two SQL guards are the same predicate, so they count as one layer. The second layer is in the store adapter: the statement also selects the namespace ID of the job group and of the unit, and the adapter refuses a row where they differ with `inventory.ErrForeignJob` and returns no entry. GetUnit names no namespace, so its SQL layer is the join alone.

## Structure

### Failed inputs on main after #5504 and #5542

- `internal/store/jobstore/apply.go` sets `StateChangedAt` from the transaction clock. Use terminal `jobs.state_changed_at_ms`, never `updated_at_ms`, phase time or replay time. Decode the spec in `jobs.body` with the job codec for apply or destroy. `current_operation` identifies a durable operation. Use the job ID for manual, scheduled, retried and background jobs alike.
- `internal/api/pulumi/updates.go` passes the authenticated principal's `JobTokenID()` at start. Use persisted `updates.job_id` when present, even before a job ends. Otherwise use the standalone `(stack_id, id)` within that stack. Never infer linkage from CLI metadata, names or timing. See `TestPulumiUpdateIdentity`. Use `ended_at_ms` from `stack.Update.end` only for non-dry-run update, destroy and import. `Mutates()` also admits other kinds.
- Count only terminal succeeded and failed results. Cancellation requests and claim loss alone have no result. In `pkg/job/phase.go`, `AfterLostClaim` preserves the claim or release event unless a recorded step can change resources. If such a step started, even if it finished before the executor stopped, the function returns `EventPhaseFailed`. Count the resulting failed apply or destroy at its committed terminal transition, never at claim expiry. In `pkg/job/state.go` a canceling job can still fail or succeed. Honor that result. An actual canceled job or `cancelled` update contributes nothing, even to the clock.

### Failed write and read path (agent decisions)

Use the accepted job transition in `(*jobstore.Store).Apply` and the update transition in each store's `saveUpdateTx` (both save variants). Keep existing authorization, claim or lease, version and fence checks. Before reading related evidence, bind the stored job namespace and unit or the update's stack and its namespace to the live inventory unit under the fence. Resolve namespace names to stable IDs in the transaction. A job unit ID has no foreign key. Reject contradictory links, malformed eligible evidence and failed reads. A linked update can stand alone without a matching job end.

Serialize both writers and deletion on the same live unit before reading evidence (SQLite write transaction, PostgreSQL row lock followed by a fresh statement snapshot). Recheck identity and current authority under lock. After the source write succeeds, read the incoming identity including that write. For a job identity check the job by ID and all linked updates via an index on `(stack_id, job_id)`. A standalone update needs only its own row. Compare the combined result with the stored winner. For the same winner merge even an older failure. Roll back source and result together on error. Retry the whole transaction on serialization conflict. Without serialization two concurrent ends could each miss the other.

The winner alone loses A's failure at 10 after B succeeds at 20 and A succeeds at 30. Reuse retained source rows. Both stores back up jobs and updates, including the link and times. Plan and log expiry (ADR 152) leaves job outcomes intact. Stack purge deletes updates (`DeleteUpdatesOfStack`). No ordinary sweep of these outcome rows was found. Any future pruning must preserve the fold before removing evidence.

Key the result by `(namespace_id, unit_id)` with a failed-only index in that order. Join on both IDs for ListUnits, GetUnit and QueryUnits and check the returned scope in the adapter. Match failed in SQL with the other states by OR, AND with other filters before paging. Keep unit:read and expose only state and since. RFC 26 surveys inventory UX. ADR 265 puts failed first so a user can find the affected unit even when another state also applies.

Delete the result on soft delete and purge in the same transaction. If deletion wins the lock, a late end must never recreate the result. Preserve the existing source transition rules for deleted units. Distinguish confirmed deletion from a lookup error. Rebuild from retained ends on same-ID stack or workspace restore before making the unit visible. Keep it across rename. Restart and takeover need no history scan.

For a same-version portable backup restore, validate source scope and recompute the winner from retained ends for each live unit before serving reads. Check any supplied result against that fold. Never assign a missing link by guesswork or substitute restore time.

## ADR check

- ADR 322 decision 1 and ADR 324 decision 1 (owner) remain current. Before the first tag, edit each dialect’s baseline in place. Opening a database with a different baseline fails with `ErrSchemaDiverged`. Neither restore path upgrades or backfills a divergent database.
- ADR 265 decisions 7 and 10–13 are current (no changes). “Both write the same fact, so the result is the same whichever comes last.” The two fenced writers preserve the existing badge order, wire fields and filter. No conflict.
- ADR 362 decision 1 (owner), extended for other references by ADRs 424 and 435, remains current. “I literally have no idea why we would ever use natural keys for any entity the user can rename or delete and recreate.” Stable IDs keep a replacement unit separate. No conflict.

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
J->>S: eligible change end plus failed result in one transaction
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
| durability | 0 | lost results per eligible commit | job and update ends |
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

- Live waits and running come from the reads above. Only the job and stack writers advance the failed result under the fence.
- A different identity replaces the winner only with a greater key. Failure for the same identity is sticky. A winning success keeps its key.
- A failed fence check leaves both the source and result unchanged.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Job change with state write | Fence check fails after failover. | Caller retries the job change after reading the new primary; no state row is kept. | Transaction rolled back; no job change and no state write. |
| Show running | Server restarts or a claim lapses while a job row stays running. | No retry: running reads the live claim at each read, so nothing is left to reconcile. | Running shows again only when a runner takes the phase over with a new live claim. |

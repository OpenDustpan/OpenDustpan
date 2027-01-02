## Context

Inventory shows per-unit states from several writers. This change adds the job-model writes and the stack-package write of failed, each in the transaction of its own write with the fence. The states slice owns the states field, the filter and the badge order.

## Decisions

1. **Store one failed result per live namespace ID and unit ID.** The table `unit_changes` keeps the winning change identity, end millisecond and failure bit, even on success. A success hides the badge and keeps older failures out. There is no acknowledge action.
2. **Combine ends before comparing changes.** For one identity take the greatest eligible end time and the OR of failures independently. Across identities take the greatest tuple of end millisecond, raw ID in unsigned byte order and source (job above standalone update for identical bytes). Use the winning millisecond for `since`. These ordering details are proposals of the agent. They avoid database collation differences and give the same answer on replay.
3. **The waits read the job rows.** Queued and awaiting-approval have no state row. The job row is the stored fact: its state and `state_changed_at_ms`, written with the fence in the transaction of each job change. The inventory reads (ListUnits, GetUnit and QueryUnits) group the open jobs of the namespace by unit ID and take the oldest transition time of each wait. The state filter of QueryUnits joins locked, queued and awaiting-approval with OR in the statement, before the page limit, so a page never loses a match.
5. **Running reads the live claim.** Running has no state row and no reconcile. The job read joins the current operation of each running job and counts it only when four checks hold: the job is running, the operation is running, the claim has an owner, and the claim expiry is later than the clock of the database. The start key binds the operation to the job and its current phase in the format of `job.PhaseKey`. Each check stops a stale running state alone. The namespace binding of the operation is transitive: the start key binds it to the job row, and decision 4 binds the job row to the namespace of the unit.
4. **Two namespace layers on the job read.** A job row names its unit by the unit ID only, and `jobs.unit_id` has no foreign key. The SQL layer keeps the jobs of the namespace of the unit: the subquery filters on the namespace ID of the read (namespace reads only), and the join binds the job group to the namespace ID of the unit. Under the outer namespace filter the two SQL guards are the same predicate, so they count as one layer. The second layer is in the store adapter: the statement also selects the namespace ID of the job group and of the unit, and the adapter refuses a row where they differ with `inventory.ErrForeignJob` and returns no entry. GetUnit names no namespace, so its SQL layer is the join alone.

## Structure

### Internal fold

`NewFold` binds one namespace ID and unit ID. Each call to `Add` keeps the
latest millisecond and any failure for the pair of source and ID. Only
that pair can overtake the winner. A refused end returns no result and
leaves the previous evidence intact. `Winner` uses the same fold for a
batch and stops at the first error.

This package computes results in memory. The database writers, restore
and inventory reads below remain separate work.


- **One rule, no database.** The package `internal/store/failed` holds the rule. An `End` has no exported field and comes only from `FromJob`, `FromUpdate`, `FromDamagedJob` or `FromUnprovenUpdate`. `Winner` folds the ends of each identity, compares the identities and refuses an end of another unit. `Merge` compares the stored winner with the fold of the identity that ended. The rebuild calls `Winner`, and the writers call `Winner` for one identity and then `Merge`. For the same evidence they give the same result. Evidence that is damaged after its end was folded is the exception, see "Damaged evidence".
- **One writer.** Only the helper that applies the rule writes the table `unit_changes`. It takes the queries of the transaction of its caller and has no method that opens one. So no result commits without its source write.

### The ends that count

| Source | Counts | Time | Identity |
| --- | --- | --- | --- |
| Job | an apply or destroy job, except a write-back job, that ends `succeeded` or `failed` | `jobs.state_changed_at_ms` | the job ID |
| Pulumi update | a non-dry-run update of kind update, destroy or import that ends `succeeded` or `failed` | `updates.ended_at_ms` | `updates.job_id`, or the update ID when it is empty |

- **A write-back job is not a change.** It has one phase, which delivers a commit, so it never changes a resource itself. The server ends it as succeeded when any final version arrives (`internal/store/jobstore/apply.go`, `closeRow`), also the version of a failed update, a refresh or a bare OpenTofu upload. So a job with the executor `write-back` gives no end, failed or succeeded. The writer and the rebuild both read `Spec.Executor` for this. The update that CI then runs counts by itself. When a write-back job cannot deliver its commit, the job shows it, and the server sends the present notification `job.failed`. **Decision of the lead, on ADR 265 decision 10.**
- **Claim loss.** Claim expiry alone gives no end. `AfterLostClaim` (`pkg/job/phase.go`) returns `EventPhaseFailed` when a step that can change resources started. That failed transition counts at its commit. A canceling job can still end failed or succeeded, and that result counts. A canceled job or update gives no end, and does not move the clock.
- **The link.** `internal/api/pulumi/updates.go` passes `JobTokenID()` of the authenticated principal at the start. Never infer a link from CLI metadata, names or times.
- `Mutates()` also admits other kinds, so it is not the filter.

### One clock

A job end has the clock of the database. Today the start and the end of an update have the clock of the server process (`pkg/stack/updates.go`, `Start` and `applyOnce`), so a slow or a fast server could put its end on the wrong side of a job end. The store therefore sets both times. `StartUpdate` sets `StartedAt`, and `saveUpdateTx` sets `EndedAt` of an update that becomes terminal. The end is never before the start. Because both have one clock, this limit matters only when the clock of the store steps back. The stored row holds the times, so a rebuild gives the same order. The lease keeps the clock of the process. On SQLite the store uses the clock of the one process.

### The write

Both save variants go through `saveUpdateTx`, and each job transition through `applyIn` (`internal/store/jobstore/apply.go`). `Apply` calls it, and so does `failPhase`, which ends an apply job whose plan read an old state version. After the source write, in the same transaction:

1. Find the live unit by its namespace ID and unit ID. With none, write no result: a late end never makes a result for a deleted unit.
2. Read the ends of the identity. For a job ID these are the job and all updates of the stack with that `job_id`. For a standalone update it is its own row.
3. Fold them with `Winner`, and call `Merge` with the stored winner. The same identity keeps its known failure and its later time.
4. Write the winner. A success keeps its row and its key, with the failure bit off, so an older failure cannot come back.

Keeping only the last winner is not enough: A fails at 10, B succeeds at 20, and the linked update of A succeeds at 30. A must win as failed, so step 2 reads the retained rows. Plan and log expiry (ADR 152) leaves job rows. No code deletes a job row. `DeleteUpdatesOfStack` removes updates only with the stack.

**Locks.** The present locks are enough. A job write and a unit delete hold the namespace row `FOR UPDATE`. `SaveUpdate` holds it `FOR SHARE`, then the stack row, so two saves of one stack are in order, and no job write runs next to a save. The result adds no lock. Never take the `@server` lock after the namespace row, and never change `FOR SHARE` to `FOR UPDATE` in `saveUpdateTx`, because two saves in one namespace would then deadlock. The statements run after the locks, at READ COMMITTED, so they see each earlier commit. A lost race on a row version gives the present `ErrConcurrentModification`. SQLite has one writer.

**Damaged evidence never stops a completion.** On main a damaged job row never fails a state write, and this stays. When the job of a linked update does not decode, or names another namespace or unit, the update commits, its identity counts as failed at the end time of the update (`FromUnprovenUpdate`), and the log names the job ID. Nothing of a foreign job is read further or shown. When `job_id` names no job row, the update counts with its own result under that identity.

The rebuild uses the same rules. A damaged job row still has the columns `state` and `state_changed_at_ms` (`FromDamagedJob`). When the state is `failed`, the row counts as failed at that time, next to each linked update, because its operation is unknown and a hidden failure is worse than one too many. With each other state it gives no end. An end that `End.Check` refuses, for example with the time 0, is left out by the writers and by the rebuild, and the log names its ID. One bad row does not stop a completion or a restore. So a row that is damaged after its end was folded can change a clear unit to failed at a rebuild. It can also clear a failed unit, when the time of the damaged job made its change the latest. This can occur only at the restore of a deleted unit, because the restore of a backup refuses a damaged job row (`CheckBackupRow`). A failed read of the database is another case: it rolls back the whole transaction.

### The read

The three inventory reads join `unit_changes` on both IDs. The statement also returns the namespace ID of the result, and the adapter refuses a row where it differs from the one of the unit with `inventory.ErrForeignChange`. The state filter matches `failed` in SQL with the other states by OR, before the page limit. The answer holds `state` and `since` only, under `unit:read`.

### Delete, restore and rebuild

The rebuild runs `Winner` over the retained ends of one live unit. The restore of a backup reads all job rows in one ordered pass, because the body decodes in Go and one query for each unit does not scale.

| Event | Result |
| --- | --- |
| Soft delete or purge of the unit | deleted in the same transaction |
| Restore of a deleted unit with the same ID | rebuilt before the unit is visible |
| Rename | kept |
| New unit with an old name | none, because its ID is new |
| Restore of a backup | rebuilt for each live unit, after all migrations of the staged rows (ADR 42 decision 10) and before reads |
| Restart or takeover | kept, no history scan |

The backup does not hold `unit_changes`. The restore computes it, as `restoreUnitState` does for `unit_state`. So no backup can supply a wrong result.

## ADR check

The [proposal](proposal.md#adr-check) lists each decision with its chain.

## Risks

- Two writers of failed can disagree on success; the fail-closed rule keeps failed until a later success clears it.
- A damaged job row can show `failed` for a change that succeeded, until the next change. The log names the job.
- A write-back job that cannot deliver its commit gives no `failed` on the unit. The job and its notification show it.
- A write-back job gives no `failed` for a CI apply of OpenTofu, because the server sees only the state upload (ADR 265 decision 10).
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
| Update end to result | T | A linked update names a job of another namespace or unit, and that job decides the badge. | check at the boundary | The job of the link must have the namespace ID and the unit ID of the update. | Change the job row, then end the update. The identity counts as failed, the update commits, and nothing of the job is in the answer. |
| Update end to result | D | A damaged job row stops each completion, and the stack stays locked. | limit | Damaged evidence counts as failed and is logged. | Damage the job body, then complete the update. It commits. |
| State version to result | T | A state upload closes a write-back job as succeeded and hides a real failure. | check at the boundary | A job with the executor `write-back` gives no end, in the writer and in the rebuild. | Fail the CI update of a unit with a waiting job. The server ends the job as succeeded. The badge shows failed, also after a rebuild. |
| Late end to store | T | A late end makes a result for a deleted unit or for its replacement. | fail closed | The result needs a live unit with both stable IDs. | Commit the delete first, then the end. No row. |
| Restored rows to store | I | A result row of another namespace names the unit. | fail closed (adapter) | The adapter compares both namespace IDs. | Send the foreign row straight to the adapter check. An error and no entry. |
| Update end to result | T | A server with a wrong clock orders its end before an older failure. | check at the boundary | The start and the end time come from the clock of the store. | Set the clock of the process 5 seconds back, then 60 seconds forward. The latest end wins each time. |

## Contracts

**UnitStates**

- Live waits and running come from the reads above. Only the job and stack writers advance the failed result under the fence.
- A different identity replaces the winner only with a greater key. Failure for the same identity is sticky. A winning success keeps its key.
- A failed fence check leaves both the source and result unchanged.

## Contract

`unit_changes`, primary key (`namespace_id`, `unit_id`). It is not in the backup.

| Column | SQLite | PostgreSQL | Meaning |
| --- | --- | --- | --- |
| `namespace_id` | `TEXT NOT NULL`, references `namespaces (id)` | `text NOT NULL`, references `namespaces (id)` | stable ID |
| `unit_id` | `TEXT NOT NULL` | `text NOT NULL` | stable ID |
| `change_id` | `TEXT NOT NULL` | `text NOT NULL` | job ID, or update ID for a standalone update |
| `change_source` | `TEXT NOT NULL` | `text NOT NULL` | `job` or `update`, held by a `CHECK` |
| `ended_at_ms` | `INTEGER NOT NULL` | `bigint NOT NULL` | Unix milliseconds, more than 0, held by a `CHECK` |
| `failed` | `INTEGER NOT NULL`, 0 or 1 | `boolean NOT NULL` | the failure bit |

Indexes on both dialects: `unit_changes_failed` on (`namespace_id`, `unit_id`) for the rows with `failed`, and `updates_job` on `updates` (`stack_id`, `job_id`) for the rows with a `job_id`. Both are partial indexes.

The port `stack.UpdateStore` returns the stored update, so the caller sees the times of the store:

```go
SaveUpdate(ctx context.Context, u Update, fence namespace.Fence) (Update, error)
SaveUpdateWithEntry(ctx context.Context, u Update, fence namespace.Fence, e audit.Entry) (Update, error)
```

`StartUpdate` keeps its signature. The comments of the three methods say that the store sets the time. The store sets the time of the audit entry of a restore to the stored end in the same transaction. The errors do not change.

`inventory.ErrForeignChange` is new: "a change result of another namespace names the unit". It is a failed read, as `ErrForeignJob` is, and the handler answers a server error.

No route, request field or error code is new. `failed` is a state of the present `states` field, and `since` is `ended_at_ms`.

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Job change with state write | Fence check fails after failover. | Caller retries the job change after reading the new primary; no state row is kept. | Transaction rolled back; no job change and no state write. |
| Result of an end | A read of the evidence fails. | The caller repeats the end. | Transaction rolled back, neither the end nor the result is stored. |
| Show running | Server restarts or a claim lapses while a job row stays running. | No retry: running reads the live claim at each read, so nothing is left to reconcile. | Running shows again only when a runner takes the phase over with a new live claim. |

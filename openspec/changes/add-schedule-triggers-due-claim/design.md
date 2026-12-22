## Context

The cursor answers which slot a caller can claim next. It cannot tell a restart whether a claimed slot led to a job. Keep that evidence separately.

## ADR check

See the [proposal check](proposal.md#adr-check) for ADR 263 and the amendments to ADR 267. Decision 6 says “A schedule fires once per period across several instances.” Decision 18 says “After an outage, at most one catch-up run starts, for the latest missed slot.” Keep the minute tick, the shared parser and spread, the one-hour minimum and the job service gates. ADR 369 decision 7 and ADR 370 decision 1 rule out using the namespace principal to start the job.

## Current contract

- In `pkg/trigger/ports.go`, `Store.NextSlot` reads the persisted cursor. Neither that read nor `ClaimDue(ctx, claim, fence, entry) error` checks access. The caller supplies the audit actor and time. A claim names a namespace, trigger and slot. It carries no save revision.
- Both adapters in `internal/store/{sqlite,postgres}/triggers.go` check the inputs and use a fenced, audited transaction. `triggerstore.ApplyClaim` reads and validates the row. `trigger.CheckClaim` checks identity, enabled schedule, whole UTC minute, schedule membership and due bounds. It accepts a matching slot from the cursor through store time plus `MaxClaimSkew` (two minutes inclusive).
- `MoveNextSlot` compares the old cursor and sets it to `trigger.NextSlot(t, claimedSlot)`, strictly after the claim. An earlier slot or a lost comparison gives `ErrNotDue`. The same transaction appends the entry for the stable unit ID. Errors leave both cursor and audit unchanged. Success starts no job and grants no recovery lease. Read “Advance on success” in the schedule spec as a postcondition. The claim already made that advance. A start must never advance a second time.
- In `pkg/trigger/dispatcher.go`, `Scheduled` rejects a zero slot before lookup and a foreign slot with `ErrInvalid` before start, without a denial record. Membership proves neither claim nor authority. A valid schedule still lacks a run-as binding. Keep `ErrRunAs` and one system `trigger.run-as-denied` audit attempt before pool lookup. Surface audit errors. Keep the independent automatic-source refusal in `pkg/job/trigger.go`.

## Proposed recovery for 2.1

This is an agent proposal. It follows the transactional outbox pattern (AWS Prescriptive Guidance) and the redelivery rule in Amazon SQS visibility timeouts. A lease bounds the wait after a crash. A durable unique key prevents a second admission even after expiry. This costs a pending row and retained completion evidence.

### Claim and retry

1. Give the minute tick an internal operation that shares the fenced transaction and `ApplyClaim` with the public port. Only the internal operation adds recovery work. Preserve direct calls, including successive claims of later slots. Never infer dispatch permission from a public success or a cursor read.
2. Read the row, a unique save revision and cursor together. Under the installation and namespace fences, lock the trigger and compare all three again. Check pending work first. While a lease is live, skip this trigger. Otherwise retry its pending slot before selecting new work. With none pending, use `LatestSlot(t, cursor, tickTime)` from `pkg/trigger/slot.go`. Check the result against the store clock in the transaction. Collapse missed periods into this one claim. Consider later unclaimed periods on a later tick.
3. Commit the cursor move, claim audit and pending insert together. Key the row by namespace and `ScheduleKey(triggerID, slot)`. Bind the stable unit, trigger, UTC slot, revision, fences, unique attempt token and expiry. Return a private handle only after commit. A conflict or failed append rolls everything back. A crash before commit leaves the old cursor.
4. Set expiry to transaction store time plus two minutes. Use the database clock on PostgreSQL and the store clock on SQLite. Sample again after lock waits for lease decisions. Tick time, audit time and skew never extend a lease. At or after expiry, compare and replace the old token and expiry under the same locks. Keep the recorded failure cause. If the previous attempt has no result, record the slot and unknown outcome once. Commit this evidence with the new attempt. Check completion first. A retry must match the saved intent and the current authority. Never apply the new-claim cursor test to a pending slot. Never repeat `ApplyClaim` or rewind the cursor. A crash after claim but before start follows this path.

### Save and admission

- Lock saves, disable, delete, pause and resume against admission. Authorize access before reading the edit snapshot. Carry its revision through validation. Compare it and recheck authority under lock. Rotate the revision on every save, even for equal slots or delete and recreate. Preserve `PutSlot`: clear on disable or non-schedule, keep an existing cursor for the same enabled frequency, otherwise take the first slot after store time. Reject stale edits without mutation.
- In the save transaction retire the old token. For an unchanged enabled schedule, unit, saver and run-as binding, move the intent to the new revision. Preserve its retry deadline and failure count. Require a fresh attempt. On disable, deletion or replacement, including a different binding for the same minute, cancel the pending intent with a reason. Keep completed keys across saves. Record the pending slot and new cursor even when equal. Only a fresh selection can use a replacement binding. Do not transfer a pending claim to another principal. For a stale tick before claim, write that comparison once in a separate fenced tick record from trusted snapshots. The failed claim itself appends nothing.
- At each retry, admission and outcome write, serialize with saves and fence changes. Match the current namespace, trigger, unit, revision, binding, fences, pending key and token. Require an unresolved attempt and a live lease for the holder and an expired one for takeover. Recheck enabled state, pause and slot membership. A stale holder cannot start, settle or count a failure. Check the deadline at the final conditional write. Hold the lock through commit so expiry during commit cannot admit a second writer.
- Before protected lookups check scope and permission. At admission verify current saver and run-as authority, stored grants, jobs pool and job gates. Serialize those checks with revocation through the job write. A dispatcher read followed by a separate start leaves a race. Keep automatic start blocked until the binding and job service can enforce this boundary. Leave manual, push, upstream and drift paths unchanged.
- In one job service transaction admit a schedule plan, persist its job ID, run-as principal, unit and schedule source with the unique namespace and schedule key, append the required audit, settle pending work and reset the failure count. Publish only after commit. Exclude revision and attempt from the key. A crash before commit rolls back the start. After commit, even with a lost reply, match the receipt to the exact intent and return the existing outcome. Retain the receipt beyond job cleanup. Stop on conflicting evidence. Never start again to resolve uncertainty.

### Failure and restore

- For a definitive refusal commit the slot, safe reason, attempt outcome and consecutive count together. The admission transaction owns denial logging. The dispatcher must not append the same denial again. Name a missing grant or use `runner.pool-required` for a missing jobs pool. Scope the audit to the trusted namespace and unit. Exclude raw input and dependency errors. Write no job or success metadata. Retry at lease expiry. Count each failed attempt once, including retries of one slot. Duplicate ticks, stale tokens, crashes and indeterminate reads do not count. Roll back on audit failure. If a dependency read fails, stop before admission. Record a safe cause if the store permits it. Otherwise recover as an unknown outcome.
- On the fifth consecutive failure pause and enqueue one notification in that transaction. Disable the trigger with the pause so public claims also fail. Block retries and new claims until explicit resume. Resume with a fresh revision and count, using the enable rule and recording disposition of the paused slot.
- Migrate existing cursors as they stand. Do not invent pending work for past claims. Gate activation until all writers understand the new rows. Drain and reconcile before downgrade. Restore cursor, pending rows, receipts, jobs, counters and audit from one consistent point. Rotate fences and invalidate old handles. Verify clock, identity, current authority and completion history before issuing fresh attempts. Quarantine malformed or mismatched rows and uncertain history, including jobs outside the backup. Require reconciliation before replay.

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
tick->>Store: claim latest or recover pending
Store-->>tick: committed attempt
tick->>Dispatcher: present attempt
Dispatcher->>Jobs: check and admit atomically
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
due --> claimed: advance cursor and retain intent
claimed --> started: commit receipt and job
claimed --> claimed: replace expired attempt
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
flowchart LR
Tick --> Store --> Dispatcher --> Jobs
```

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| API and tick input | T | A caller forces extra runs with a foreign slot or a sub-hour frequency. | boundary check | Save allows presets and 5-field UTC cron, and refuses sub-hour and never-run. | Save lists and steps below one hour; each is refused. |
| API and tick input | T | A caller forces extra runs with a foreign slot or a sub-hour frequency. | encode or contain | CheckClaim calls IsSlot. Store queries use placeholders. | Send a non-slot value straight to ClaimDue; it claims nothing. |
| API and tick input | T | A caller forces extra runs with a foreign slot or a sub-hour frequency. | authorize at point of use | The tick checks the stored grants of the run-as principal. | Tick with a revoked grant; nothing starts and a record is written. |

## Contracts

**trigger**

- Invariant: One slot of one trigger starts at most one plan job.
- Invariant: Missed slots collapse to the latest slot.
- Invariant: The trigger holds the stable unit ID.
- A public claim commits the cursor and audit together.
- A retry uses the original schedule key and a new token.

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407): a feature that needs the server to act is not available without runners. The API says why. The schedule spec requires a jobs pool at setup and again at start.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`schedule-triggers`).
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request that sets up the feature. It runs again when the work is due, because a person can delete the last pool after the setup. A due check starts no job and writes an audit entry with the code.

## Context

The store keeps the next slot of each enabled schedule trigger (the cursor). `ClaimDue` moves the cursor and appends the audit entry in one transaction. After that commit nothing knows that a job is still missing, so a crash before the start loses the slot. No production code calls `ClaimDue` or `Dispatcher.Scheduled` today.

This design keeps the claimed slot in a row until the slot has an outcome.

## ADR check

The [proposal](proposal.md#adr-check) holds the ADR check. Three rules shape this design:

- ADR 267 decision 18 (product manager): "After an outage, at most one catch-up run starts, for the latest missed slot."
- ADR 369 decision 7 (owner): the job acts as the run-as principal of the trigger, "not with the grants of the last saver".
- ADR 370 decision 1 (owner): no fallback to a principal of the namespace.

## Decisions

These points are proposals of the agent. None of them is an owner decision.

1. **The claim writes a delivery.** The transaction that moves the cursor also writes one `pending` row in `schedule_deliveries`. Both are stored, or none is. The one exception is a slot that was used before, see "The claim".
2. **The store selects the slot.** `ClaimDue` takes no slot from its caller. In its transaction it reads the trigger, the cursor and the clock of the store, and takes the latest due slot (`LatestSlot`). It checks the slot with `CheckClaim` before the write. So no caller can give a foreign, old or future slot, and the time of the tick is not an input.
3. **A newer slot wins.** The claim of a newer slot ends an older pending delivery of the trigger as `superseded`, in the same transaction. A try and its commit also refuse a slot when a newer one is due. So the order of the tick and the worker after an outage does not matter: at most one job starts, for the latest slot.
4. **One delivery engine.** A delivery uses the delivery worker, the claim of a try, the waits, `classify`, `job.ErrCheckUnavailable`, `StartForDelivery` and the retention of the change `write-state-version-unit-state-follows-trigger-start`. This design states only the differences. That change lands first.
5. **A rule refuses the slot. An outage and a full job limit wait.** A refusal ends the delivery with its reason and one audit entry. The next slot is the next try. An outage gets more tries, until a newer slot is due or 24 hours after the claim.
6. **Five refused slots in a row pause the trigger.** Only the outcome `refused` counts, one time for each slot. `started` sets the count to 0. An outage, a full job limit, `superseded`, `canceled` and `expired` do not change it. An hourly trigger pauses after 5 hours and a daily one after 5 days. A pool that is away for some minutes pauses nothing. ADR 263 decision 16 (product manager) pauses a drift schedule after 5 failed checks. Here an outage does not count.
7. **A pause is not a disable.** The trigger keeps `enabled`, and the API shows the pause and its reason. A save does not end it. A person ends it with the resume route.
8. **Only a change that matters cancels.** A save that changes the frequency, the run-as principal or `enabled` cancels the pending delivery. Any other save keeps it, also a save by another person.
9. **A restore starts no old slot.** The restore cancels each pending delivery. The cursor then gives at most one catch-up job.

## Structure

- **No claim without a delivery.** `ClaimDue` is the only writer of the cursor after a save or a resume, and it writes the delivery, except for a slot that was used before. There is no second claim path.
- **No slot from outside.** No port, route or operation takes a slot. The worker reads it from the delivery, and checks it again with `IsSlot` before the start.
- **One way to start.** The activation removes `Dispatcher.Scheduled`. The job starter accepts a schedule start only from a claimed delivery that is not the zero value, as for a follows delivery. A start for a forge event stays refused.

## The tick

The durable schedule `trigger.schedule` runs one operation each minute (ADR 267 decision 18). The operation has no input that it trusts. It only does this:

1. It reads a page of due triggers: enabled, not paused, with a cursor at or before the clock of the store, in a namespace that the fence of this installation covers. A page has at most 100 triggers and at most 10 of one namespace, in the order of the namespace ID, the next slot and the trigger ID. So the oldest slot of a namespace comes first.
2. It calls `ClaimDue` for each of them, one transaction for each trigger. An error of one trigger is logged with its ID and does not stop the others.
3. It reads the next page until the last namespace. Then it starts again at the first one, until a pass claims nothing or 45 seconds passed. So a namespace with more than 10 due triggers gets more in each pass, and no trigger waits for good.

The worker then tries the pending deliveries, with the fairness of the follows deliveries: at most one try for each namespace in a round. Two processes that run the tick at the same time are safe, because the second claim finds no due slot (`ErrNotDue`). The worker can run before the tick: check 2 of a try then ends an old slot as `superseded`, and the tick claims the latest one.

## The claim

In one transaction, in this order:

1. Check the fence and take the namespace row.
2. Read the trigger row. It must be an enabled schedule trigger that is not paused, with the run-as principal that the tick read. If not, `ErrNotDue`. So the entry never names a principal that a save replaced.
3. Read the clock of the store after the lock. Take the latest slot from the cursor to that time. With none, `ErrNotDue`.
4. End an older pending delivery as `superseded` with the newer slot.
5. Write the delivery with the target unit and the run-as principal of the trigger.
6. Move the cursor to the first time of the frequency after the slot (`NextSlot`).
7. Append one audit entry with the trigger, the slot, the older slot that it superseded, and the number of periods that it skipped.

A failure of a step changes nothing. The same slot is due at the next tick. Two cases commit something else:

- **The slot was used.** The clock of the store moved back, and a save then computed a slot that has a row. The claim moves the cursor, writes no delivery, appends one audit entry with the slot and the reason `slot-used`, and returns `ErrNotDue`.
- **The row does not validate, or the cursor is not a time of the frequency.** The claim pauses the trigger with the reason `trigger.delivery-corrupt`, appends one denied entry that holds no value of the row, and returns `ErrInvalid`. So a damaged row does not come back each minute. When the target unit is valid, it also sends the notification `trigger.schedule-paused`, because the API cannot show a row that does not validate.

## The try

The checks of a try, in this order. Each one that fails stops the try before the next lookup:

1. The delivery: valid IDs, a slot in whole UTC minutes, the namespace of the fence.
2. The trigger: it exists, validates, is enabled and not paused, the slot is a time of its frequency, and its target and its run-as principal are the ones of the delivery. Its next slot is later than the clock of the store. If not, a newer slot is due: the delivery ends as `superseded` and names the latest due slot. The tick claims that slot.
3. The run-as principal: an enabled service principal of this namespace with the same ID.
4. Its current grants and reach for the start on the target. The last saver is not checked. The saver is only the configurer in the entry.
5. The runner pool with the purpose `jobs`, and the gates of the job service.

**The commit** is `job.Store.CreateForDelivery`. It stores the job with the source kind `schedule`, the dispatch, the audit entry, the outcome `started` and the count 0 in one transaction. In it, it checks again the claim ID and `pending`, the trigger with its next slot, and the principal with its grant under the grant lock. A newer due slot gives `job.ErrDeliverySuperseded`.

**The key.** The primary key of the delivery is the durable proof that a slot was used. `ScheduleKey(trigger, slot)` is the idempotency key of the job and only a second layer, because a job key names its job for 24 hours only.

**Lock order**, the same as for a follows delivery: the grant lock, the fence (the namespace row), the trigger row, the delivery, the job rows. The claim, a save and a resume take no grant lock, except the save with a binding (`PutBound`), which takes it first. No step goes back.

**The clock.** Each time comes from the clock of the store, read after the locks. When that clock moves back, a try that is planned more than 61 minutes ahead is due at once, because no wait is longer than the claim and 60 minutes. This rule is in the shared `Claim` and in `DueNamespaces`, so it holds for both kinds.

## Results

The table "Results of one try" of the follows design applies, with these differences:

| Result | Outcome | Reason | Count |
| --- | --- | --- | --- |
| A refusal by a rule or a missing right | `refused` | the code of the follows table | plus 1, and a pause at 5 |
| The slot is not a time of the present frequency, or the trigger changed | `canceled` | `trigger-changed` | no change |
| A newer slot is due | `superseded` | none, the row names the newer slot | no change |
| 24 hours after the claim | `expired` | the code of the last try | no change |

A refusal by the job service writes no entry of its own (`StartForDelivery`). The end of the delivery writes the one entry. The actor is the run-as principal, and the entry names the trigger, the slot, the reason and the last saver as the configurer. The entry of a claim has the same actor. A `superseded` delivery that a try ended has no entry of its own, as for a follows delivery: the row is the record. When the server cannot resolve the principal, the entry names the actor that the dispatcher uses today for that refusal, and no value from the row.

An outage of 20 minutes or more appends the notification `trigger.delivery-delayed`, one for each trigger and outage, as for a follows delivery. For a schedule it has the attribute `triggerKind` = `schedule` and no source, and `notify.Reader` checks `unit:read` on the target only. A notification of a follows trigger with no source is still refused.

## Pause and resume

The transaction that ends the fifth refused delivery in a row also sets the pause with the last reason, and appends one notification `trigger.schedule-paused` and one audit entry `trigger.schedule-paused`. The store builds both from the entry of the refusal, with the same actor and object, because only the store knows the count. A paused trigger gets no claim. A fire by hand still works, as the caller.

`POST .../resume` needs `unit:manage` on the target. It clears the pause and the count, sets the cursor to the first slot after the clock of the store, and appends an audit entry that names the person. So no catch-up job starts for the paused time. It checks the runner pool, as a save does. On a trigger that is not paused it changes nothing and answers 200. On a paused trigger that is off it ends the pause and sets no next slot. It computes a new next slot, so it also repairs a wrong cursor. A row that does not validate answers 404 on each route except the delete, as today. A person deletes that trigger and makes it again. The audit entry of the pause is the record. A refusal goes through the shared denial limiter, as for a save.

## Saves, deletes and restore

| Change | The pending delivery | The cursor |
| --- | --- | --- |
| Another frequency | canceled, `trigger-changed` | the first slot after the save |
| Another run-as principal | canceled, `trigger-changed` | kept |
| Off | canceled, `trigger-changed` | none |
| On again | none | the first slot after the save |
| Any other save | kept | kept |
| Delete of the trigger or of the target | canceled, `trigger-gone` or `unit-gone` | goes with the trigger |
| Move of the target to another namespace, or delete of the namespace | canceled, `unit-gone` | goes with the trigger |
| Disable or delete of the run-as principal | kept, and the next try ends as `refused` | kept |
| Restore of a backup | canceled, `restored`, one entry for each namespace with the count | kept, so at most one catch-up job |

Each cancel is in the transaction of the change and has an audit entry. The answer of a save gives `canceledDeliveries`. The backup holds the deliveries, the count and the pause. The staged check applies the rules of a row. The restore clears `started_by`, as for a follows delivery.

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
participant T as Tick
participant S as SQL store
participant W as Delivery worker
participant J as Job service
T->>S: due triggers
T->>S: ClaimDue moves the cursor and writes one pending delivery
W->>S: claim one due delivery
W->>J: StartForDelivery
J->>S: job, audit entry and outcome in one transaction
```

The states of a delivery:

```mermaid
stateDiagram-v2
[*] --> pending: claim of a slot
pending --> pending: outage or full job limit
pending --> started: job stored
pending --> refused: rule
pending --> canceled: save, delete, restore
pending --> superseded: newer slot
pending --> expired: 24 hours
```

Modules that the change touches:

```mermaid
flowchart LR
P1[internal/api/triggers] --> P3[pkg/trigger]
P2[pkg/trigger/triggertest] --> P3
P5[internal/store/triggerstore] --> P3
P5 --> P4[pkg/job]
P6[pkg/job/jobtest] --> P4
P7[internal/store/sqlite] --> P5
P8[internal/store/postgres] --> P5
P9[pkg/notify]
P10[pkg/backup] --> P3
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| reliability | 1 | plan job at most for a slot | one schedule trigger across two server processes |
| recovery | 1 | catch-up job at most | one trigger after an outage |
| reliability | 0 | claimed slots with no delivery after a crash | the claim |
| timeliness | 1 | tick per minute | `trigger.schedule` |

## Risks

- A rule that refuses at the minute of the slot loses the whole period, for example one day with a pool that is deleted and made again. The trigger shows the refusal, and a person can fire it by hand.
- One tick claims many triggers when many slots are at the same minute. The spread, the page and the limit of 45 seconds bound it. A claim that comes later takes the same slot.
- A schedule that is refused each time needs 5 slots to pause. Until then each slot has one audit entry.
- The commit takes the one grant lock of the installation, as each follows start does.

## Threat model

Data flow and trust boundaries:

```text
tick -> ClaimDue -> delivery -> delivery worker -> job service
resume route -> trigger manager -> store
backup file -> staged check -> deliveries
```

Each row names the guard of one layer. The hostile test sends its input straight to that layer. The test must fail when the guard is removed.

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Save | T | A frequency below one hour forces extra deliveries. | boundary check | Save allows presets and 5-field UTC cron, and refuses a gap below one hour and an expression that never runs. | Save lists and steps below one hour. Each is refused. |
| Claim | T | A changed cursor gives a slot that the frequency does not have. | boundary check | `CheckClaim` on the selected slot. | Store a cursor between two slots. The claim takes only a time of the frequency. |
| Delivery | T | A changed or restored delivery names another slot, namespace, target or principal. | boundary check | Checks 1 and 2 of a try. | Change one field at a time. No job starts, and one entry is written. |
| Claim | T | Two processes claim one slot. | limit | The cursor moves in the transaction, and the primary key of the delivery. | Race two claims. One delivery and one entry. |
| Worker | T | After an outage the worker commits an old slot before the tick claims the new one. | boundary check | The next slot in check 2 and in the commit. | Run the worker before the tick. One job, for the latest slot. Then test the commit alone. |
| Notification | I | A reader of no unit gets the notification of a schedule, or a follows notification loses its source check. | authorize at point of use | `notify.Reader` with `triggerKind`. | Read both kinds with no source, with and without `unit:read` on the target. |
| Commit | E | The binding, the frequency or the grant changes after the checks. | authorize at point of use | The checks of the commit. | Pause before the commit, then rebind, change the frequency, disable and revoke, on both stores. |
| Commit | T | A worker with an old claim commits. | limit | The claim ID and `pending`. | Claim two times, then commit with the first claim. |
| Try | E | The delivery uses the grants of the last saver. | authorize at point of use | Only the run-as principal is checked. | Remove the grant of the principal and keep the one of the saver. Refused. Then the reverse. Started. |
| Tick | D | One namespace takes the whole tick. | limit | At most 10 triggers of a namespace in a page. | 1000 due triggers in one namespace and 1 in another. The one is claimed in the first pass, and each of the 1000 gets a claim. |
| Worker | D | An outage makes endless tries. | limit | The waits, the newer slot and 24 hours. | Fail each try with a controlled clock and count the tries. |
| Worker | D | An outage pauses each schedule. | fail closed and record | Only `refused` counts. | Fail each read of a try for 5 slots. No pause. |
| Worker | R | A refusal has no record, or two. | fail closed and record | The outcome, the count and the entry are one transaction with one writer. | Fail the audit write. The delivery stays pending and the count does not change. |
| Resume | E | A person with no right starts a paused schedule again. | authorize at point of use | `unit:manage` in the route and in the manager. | Call each layer without the grant. 404 or 403 as for a save, and one denied entry. |
| Restore | T | A backup starts an old slot. | fail closed | The restore cancels pending deliveries. | Restore a pending delivery that is due. No try runs. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Claim | The process stops before the commit. | The next tick. | The slot is still due. |
| Start | The process stops after the claim. | The worker, when the claim of the try and its wait end. | One pending delivery. |
| Commit | The answer is lost. | The next claim of a try finds no pending delivery. | One job. |
| Try | A dependency is down, or a job limit is full. | 1, 5, 15 and 60 minutes, then each 60 minutes. | `pending`, then `started`, `superseded` or `expired`. |
| Tick | An outage misses periods. | The next tick claims the latest slot only. | One delivery. |

## Activation

The run-as principal of a schedule trigger, the proof in the job service and the delivery engine must exist first. Then one pull request starts the tick, removes `Dispatcher.Scheduled` and removes the refusal of a schedule start in the dispatcher and in the job starter. Before it, no production code calls `ClaimDue`. No tag shipped a trigger table, so each dialect gets the tables in its baseline, with no conversion.

A schedule plan that reads an output of another unit stays refused, as on main. A later change decides its proof.

## Contract

Times are Unix milliseconds in the store and RFC 3339 in UTC in the JSON.

**Ports in `pkg/trigger`.** These replace the present `ClaimDue`, which takes a slot, and add two methods to `Store`:

```go
// DueTriggers returns up to limit due triggers after the cursor after, at most
// perNamespace of one namespace, in the order of the namespace ID, the
// slot and the trigger ID. The clock of the store decides what is due.
DueTriggers(ctx context.Context, after DueCursor, limit, perNamespace int) ([]DueTrigger, error)
// ClaimDue takes the latest due slot of the trigger and writes its pending
// delivery. It returns ErrNotDue when no slot is due, when the trigger is off or
// paused, or when its run-as principal is not d.RunAsID, and for a slot that was used
// before. It returns ErrInvalid
// for a damaged row, which it pauses, and ErrNotFound, namespace.ErrFenced and
// audit.ErrInvalidEntry. e holds the actor. The store adds the target
// unit, the slots and the last saver as the configurer. For a damaged row it
// makes the entry a denied one with no value of the row.
ClaimDue(ctx context.Context, d DueTrigger, fence namespace.Fence, e audit.Entry) (time.Time, error)
// Resume ends the pause of the trigger. It returns ErrNotFound, ErrInvalid for
// a trigger of another kind, and namespace.ErrFenced.
Resume(ctx context.Context, ns namespace.Name, id ID, fence namespace.Fence, e audit.Entry) error

type DueCursor struct {
	Namespace namespace.ID
	NextSlot  time.Time
	Trigger   ID
}
type DueTrigger struct {
	Cursor DueCursor
	Name   namespace.Name
	// RunAsID is the stable ID of the run-as principal. It is empty when the
	// trigger names none.
	RunAsID string
}
```

`ErrDisabled` leaves the errors of `ClaimDue`: the tick reads only enabled triggers, so a trigger that is off is not due.

Each method of `DeliveryStore` serves both tables. `DueNamespaces` returns a namespace with a due row in either one. `Claim` takes the row with the oldest `next_attempt_ms` of both, and on a tie the follows delivery. `LastDelivery` reads the table of the kind of the trigger. `DeliveryEnd` gets the constructor `SupersededSlot(slot time.Time)` next to `Superseded(version)`, and `End` refuses the one of the other kind. `ClaimedDelivery` and `Delivery` get the method `Slot() (time.Time, bool)`, `Trigger` gets `FailedStarts int`, `PausedAt time.Time` and `PauseReason string`, which `Put` and `PutBound` ignore: they keep the stored values, so a save cannot end a pause, and `job.DeliveryRef` gets the field `Slot time.Time`, which is zero for a follows delivery. A value has a version or a slot, never both, and the constructor checks it.

**Tables.** IDs, outcomes and codes are `TEXT`. Times and counts are `INTEGER` on SQLite and `BIGINT` on PostgreSQL.

`schedule_deliveries`, primary key (`namespace_id`, `trigger_id`, `slot_ms`):

| Column | Meaning |
| --- | --- |
| `namespace_id`, `trigger_id`, `slot_ms` | what the delivery is for |
| `target_unit_id`, `run_as_id` | the values of the trigger at the claim, `run_as_id` can be empty |
| `outcome`, `reason`, `limit_name`, `limit_value`, `job_id`, `started_by` | as in `follows_deliveries` |
| `newer_slot_ms` | only for `superseded`, else 0 |
| `claimed_at_ms`, `ended_at_ms` | `ended_at_ms` is 0 while pending |
| `attempt_count`, `next_attempt_ms`, `claim_id`, `outage_since_ms`, `notified_at_ms` | as in `follows_deliveries` |

The partial indexes are (`namespace_id`, `next_attempt_ms`) for the pending rows and (`namespace_id`, `ended_at_ms`) for the rows that can go. The claim deletes old rows with the rule of the follows design.

`triggers` gets `failed_starts` (default 0), `paused_at_ms` (0 when not paused) and `pause_reason` (default empty). An index on the cursor of enabled triggers that are not paused serves `DueTriggers`.

**`GET .../triggers/{trigger_id}`** (`unit:read` on the target, as today). A schedule trigger gets:

```json
{"failedStarts": 5,
  "paused": {"at": "2026-12-22T01:22:04Z", "reason": "runner.pool-required"},
  "delivery": {"slot": "2026-12-22T01:22:00Z", "state": "refused", "reason": "runner.pool-required",
    "attempts": 1, "claimedAt": "2026-12-22T01:22:02Z", "endedAt": "2026-12-22T01:22:04Z"}}
```

`nextSlot` is there for an enabled trigger that is not paused. `paused` is not there when the trigger is not paused, and `delivery` is not there before the first claim. A pending delivery has `nextAttemptAt` and `expiresAt` in place of `endedAt`. `started` adds `job.id`, and `superseded` adds `newerSlot`.

**`POST .../triggers/{trigger_id}/resume`** (`unit:manage` on the target), no body. It answers 200 with the trigger. Errors: 400 `trigger.invalid` (`trigger.ErrInvalid`) for a trigger of another kind, 404 as for each trigger route, and 409 `runner.pool-required` (`runner.ErrPoolRequired`).

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407): a feature that needs the server to act is not available without runners. The API says why. The schedule spec requires a jobs pool at setup and again at start.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`schedule-triggers`).
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request that sets up the feature. It runs again when the work is due, because a person can delete the last pool after the setup. A due check starts no job and writes an audit entry with the code.

## Context

Both SQL stores record the last final state version of a unit, but nothing tells its followers. No production code calls `Dispatcher.Upstream`. The dispatcher and the job starter both refuse an automatic follows start, and they keep that refusal until task 2.4 is complete.

This design adds the durable link from a final OpenTofu version to one plan for each follower.

## Decisions

1. **The delivery is the event, one row for each follower.** The transaction that makes a state version final also writes one `pending` delivery for each enabled follows trigger of the source. Both are stored, or none is. There is no separate event that a worker must expand later, so no crash can leave half of the followers. When nobody follows, there is no row.
2. **Newer version wins.** The same transaction ends each older pending delivery of the source as `superseded` and names the newer version. So a trigger has at most one pending delivery, and that delivery names the last final version. Until the activation removes it, a direct `Dispatcher.Upstream` call with an older version still returns `ErrVersionMismatch`.
3. **One transaction decides the outcome.** The job, its audit entry and the outcome `started` commit together. A refusal and its audit entry commit together. A lost answer of the commit needs no repair: the next claim finds the outcome in the row.
4. **A rule refuses. An outage and a full job limit wait.** A refusal by a rule or a missing right ends the delivery with its reason and one audit entry. Only an outage or a full limit of open jobs gets another try. Both are temporary. The table "Results of one try" is the full list.
5. **A try can wait for at most 24 hours.** The waits after a failed try are 1, 5, 15 and 60 minutes, and then 60 minutes each time. After 24 hours from the publication the delivery ends as `expired`. The person sees the outcome on the trigger and fires the version by hand.
6. **Only a change that matters cancels.** A save that changes the source, the run-as principal or `enabled` cancels the pending delivery of the trigger. Any other save keeps it. The answer of the save gives the count. Each canceled delivery has an audit entry with the reason.
7. **A person can fire a version by hand.** The fire route takes an optional `version`. The server never replays a version on its own.
8. **A restored version starts nothing on its own.** See "Backup and restore".
9. **Grant check at each read.** The job carries the trigger ID. For a plan that a person started, the read handler resolves the last saver by stable ID and checks the current grants of the saver and of the caller. For an automatic plan it checks only the run-as principal of the trigger, never the saver (ADR 369 decision 7), and only when the start is proved. Before the activation nothing proves a start, so the server refuses each such read. After it, the proof is the delivery row together with the live claim of the job. See "Proof of an automatic start". Deny on a missing, deleted or disabled principal. The check fails closed: a job that the namespace service started without a trigger reference (a schedule or forge job) gets no grants for a shared output of another unit and the hidden 404 answer. The audit entry of a refusal names the cause class, so an operator can tell a saver that is gone from a lost grant and from a store error.

These points are answers of the lead for task 2.4, given on 22 December 2026: 4, 5, 6, 7, 8, the retention, the notification and the handling of a corrupt row. The other points are proposals of the agent. None of them is an owner decision.

## Structure

- **No event without its deliveries.** One `INSERT ... SELECT` in `publishUnitState` writes the rows. `publishUnitState` is the only writer of `unit_state` in each store, and a test proves it (`internal/store/sqlite/unit_state_queries_test.go`). So no path can publish a final version and skip its followers.
- **No outcome without its record.** The type `ClaimedDelivery` in `pkg/trigger` has unexported fields. The SQL adapters make a value with a constructor that checks it, and each caller refuses the zero value. The guard is the check of the claim ID in the store, not the type. Each method that ends a delivery from a try takes it, together with the audit entry. The other exits of a pending row are statements in the transaction of a newer publication, a save, a delete or a restore. Each writes its audit entry there, with one exception: a `superseded` row has no entry, because the state write that ends it holds the namespace row in share mode and cannot append in order. The row is the record, and it names the newer version.
- **One place for the class of an error.** The function `classify` returns the unexported type `tryResult`, whose only constructors are `refused(code)`, `canceled(reason)` and `retry(reason)`. An error that `classify` does not know gives `retry` with the code `internal`. It ends at 24 hours, so an unknown error cannot retry forever.
- **An outage is never a refusal.** Four places on main hide a failed read inside a sentinel of a refusal: `checkGates` (`job.ErrGateEnforced`), `actorOf`, `allows` and `checkService` in the dispatcher (`trigger.ErrRunAs`), `Binding.Check` (`trigger.ErrRunAs`), and `UnitNamespace` of the PostgreSQL store (`job.ErrInvalid` with `job.ErrUnitOutsideFence`). `StartForDelivery` and the check at the commit return the NEW sentinel `job.ErrCheckUnavailable` for each failed read. `classify` looks for it first, then for the cancels, then for the refusals. A changed trigger has its own result and is never `trigger.ErrRunAs`.
- **One way to start.** The activation removes `Dispatcher.Upstream` from the port. The job starter accepts a follows start only from a `ClaimedDelivery` that is not the zero value. It continues to refuse each automatic start of a schedule and of a forge event.
- `followsKey` takes the trigger ID and the checked version ID and gives the idempotency key (`trigger.UpstreamKey`). The key names a job for 24 hours only (`pkg/job/store.go`, `Create`). So the delivery row, and not the key, is the proof that a version was used. The key stays as a second layer.

## Publication

`publishUnitState` writes the deliveries in these cases, for a workspace only:

| Write | Deliveries |
| --- | --- |
| A write without a lock (`writeFinalize`), also from a workstation, a job, a claim merge or `FinalizeRestore` of one workspace | for the new version |
| A forced release (`publishFencedState`) | for the version of the release |
| A normal release that makes the current version final (`FinalizeReleasedUnitState` returns a row) | for the current version |
| An upload under a lock | none, the version is not final |
| A release with no new version, a failed fence or claim, a rollback | none |
| The restore of a backup (`restoreUnitState`) | none |
| The end of a Pulumi update | none in this slice |

**A bad row cannot stop a state write.** The statement copies the stored IDs of the trigger rows as they are. It decodes nothing, and the copied columns have no `CHECK`. It uses the version ID and the unit ID that the state write already checked. A second row for the same key changes nothing (`ON CONFLICT DO NOTHING`). A trigger row that is corrupt gives a delivery that the first try refuses. Only a failure of the database itself fails the statement, and then the state write fails too, as it does for the inventory.

**The cost.** The write adds one update and one insert. The insert writes at most the number of followers that the installation allows for one source (default 50). One more statement deletes old rows, see "Retention". The present index `triggers_source` finds the triggers.

## One try

The worker runs in each server process and asks for work every 5 seconds, as the notification dispatcher does. It takes only namespaces that the fence of this installation covers.

**Agent decision for the oldest due row.** Follow `ClaimNotificationDeliveries`. Use the earliest `next_attempt_ms` up to and including the store time. Break ties by trigger ID, then version ID, both in ascending byte order. Restrict the search to pending rows of the stable namespace ID from the checked fence. [PostgreSQL](https://www.postgresql.org/docs/18/sql-select.html#SQL-FOR-UPDATE-SHARE) skips locked rows so one busy row can wait for another round. [SQLite](https://www.sqlite.org/lang_transaction.html) takes its write lock at `BEGIN IMMEDIATE`.

`TestFollowsDeliveryDue` checks the selection in both stores. `TestFollowsDeliveryUpdate` checks the conditional write, replay and rollback. As in `MoveTriggerNextSlot`, compare the stored values again at the write. `ClaimFollowsDelivery` requires the namespace and the failover version of the fence, the same pending `DeliveryClaimRow` and a due time at or before the store time. It replaces the claim ID, increments the count and sets the next try from the validated proposal. A change to any field of the claim snapshot gives zero updates.

Task 2.4.1 still needs to call both statements in one fenced transaction. Lock the candidate with `LockDueFollowsDelivery`, validate it and compute the proposed claim before the write. Require exactly one changed row and successful commit before issuing a receipt. Selection alone gives no authority to start a job.

**Agent decision for a damaged due time.** The statements of this slice take a row as due only when its next try is at or before the store time. A pending row with a time far in the future is not selected yet. It blocks no other row, and only a clock that moved back or a direct change of the database makes such a row. Task 2.4.1 adds the rule that a try planned more than 61 minutes ahead is due at once to each statement. No production code calls the statements before that task.

**Agent decision for the wait write.** As in `ClaimFollowsDelivery`, repeat the claim snapshot check in the update. `WaitFollowsDelivery` requires the namespace and the failover version of the fence, a pending row with the same nonempty claim ID, and a store time before the publication deadline. Use the retry time from `ClaimedDelivery.RetryAtMS` (#6067). The retry must be in the future and no later than the fallback time set at claim. The two times can coincide at the 24-hour deadline. The update clears the claim ID, keeps the attempt count and records the reason from “Results of one try”. The first failure starts the outage. Later failures keep its start and notification mark even when the reason changes. A wait writes no audit entry.

`TestFollowsDeliveryWait` covers the statements on both stores. Task 2.4.1 still needs to check the original receipt and live lease against the locked row with the store clock, then require exactly one update in the fenced transaction. Task 2.4.7 must append and mark a due notification in that transaction. The fallback time alone proves no lease.

**Agent decision for expiry on selection.** Follow `trigger.ID.ClaimDelivery` (#6067) and the results table below. The private statement `ExpireDueFollowsDelivery` ends a pending row only when both the next attempt and the publication deadline have arrived. It preserves the try count and the last wait reason and limit. With no recorded reason it returns `not-tried`, including when a worker stopped before recording a result. The statement returns the reason it wrote so the audit can use the same code.

`TestFollowsDeliveryDueExpiry` exercises both stores with the same audit lock as `RefuseCorruptDelivery`. The test has no principal or trigger record and covers only the fallback audit. Task 2.4.1 still needs to validate the locked row, distinguish corruption from a failed read, resolve the actor and configurer and append the entry in the same transaction. Expiry with a live receipt uses a separate path.

**Agent decision for a damaged delivery.** Use the name of the fenced namespace as the audit object. The audit entry requires an object (`audit.Entry.Validate`), and no unit ID from the delivery is trustworthy. As when the dispatcher cannot resolve the actor, record the system subject and no principal metadata. `TestFollowsDeliveryCorrupt` checks the terminal write and denial together under the namespace audit lock. The private store helper assumes the caller has already established corruption. Task 2.4.3 still needs the checks that distinguish a bad row from a failed read and call this helper only for a bad row.

**Agent decision for a damaged history.** The claim row holds no reason, limit, starter or end time, so `trigger.ID.ClaimDelivery` cannot see that one of them is damaged. The expiry statement refuses such a row and changes nothing. The aged row would then stay the oldest one, and each later round would select it again. So `refuseBadHistory` checks these columns of the locked row before `ClaimDelivery`, for a row of any age. It ends a bad row as `refused` with one `trigger.delivery-corrupt` denial in the same transaction. `TestFollowsDeliveryBadHistory` puts a valid row behind each bad one on both stores. The expiry statement keeps its own conditions and does not rely on this check. This check does not cover the two times of the outage. The statements that end a row clear both, so a bad value stops no delivery, but it can suppress or misdate the notification of task 2.4.7. The check of the whole row in task 2.4.3 covers them before that task uses them.

**Agent decision for the namespace round.** Follow the page bound of `namespace.Service.PageNamespaces` (1 to 1001). Start after the last stable ID even if it has gone. Wrap once in byte order ([PostgreSQL C](https://www.postgresql.org/docs/18/collation.html), [SQLite BINARY](https://www.sqlite.org/datatype3.html#collation)). For each namespace, check whether any pending delivery is due at or before the store time. The `follows_deliveries_due` index supports this check. Return only the ID and current name. A delivery without a matching ID cannot select a namespace. Return only the namespaces whose primary installation is this one. The fence refuses a claim in another namespace, so it must not use a place in the round. A namespace with a damaged ID or name gets no turn and does not stop the others. The page counts it, and its cursor moves past it. The worker of task 2.4.9 logs a count above zero. A malformed delivery still needs the checks in 2.4.3. This private read takes no lock on a delivery. Before claiming, the worker must check the fence against the same ID and select a due row under lock. Task 2.4.1 still needs the port and its suite.

**Fairness.** A round takes at most one due delivery from each namespace. The next round continues after the last namespace of the round before. A process runs at most 4 tries at the same time. So a namespace with 1000 due deliveries delays another namespace by one round. A round that found work is followed by the next round at once, and the 5 seconds count only after a round with no work.

**The claim.** One conditional update selects the oldest due pending row of the namespace. It sets a new `claim_id`, adds 1 to `attempt_count` and sets `next_attempt_ms` to the time of the claim plus 60 seconds plus the wait of this try. So a worker that stops needs no cleanup: the row is due again at that time. The count changes only at the claim. A try has a timeout of 45 seconds, which is less than the 60 seconds of the claim, and nothing renews a claim. The next try is never later than 24 hours after the publication, or the end of the claim when that is later. So a row does not stay `pending` for a long wait after its end. All times come from the clock of the store.

**The checks of a try**, in this order. Each check that fails stops the try before the next lookup:

1. The row: valid IDs, a version ID of the allowed bytes, the namespace of the fence.
2. The trigger: it exists, validates and is enabled, and its source, its target and its run-as principal are the ones of the row.
3. The run-as principal: an enabled service principal of this namespace with the same ID.
4. Its current grants and reach for the start on the target, and for `unit:read` on the source. Both units are checked by their stable IDs.
5. The runner pool with the purpose `jobs`, and the gates of the job service.

**The commit.** `job.Store.CreateForDelivery` stores the job, the dispatch, the audit entry and the outcome in one transaction. In that transaction it checks again:

| Check in the transaction | A try of the worker | A fire by hand with a version |
| --- | --- | --- |
| The row | pending, with the claim ID of this try | missing, `refused`, `canceled` or `expired` |
| The trigger | exists, is enabled, and has the source, the target and the run-as principal of the row | exists, is enabled, and has the source and the target that the fire read |
| The version | the last final version of the source | the last final version, or the restored version with no lock and no newer version |
| The grants | the run-as principal holds the start action on the target and `unit:read` on the source, under the grant lock as `PutBound` does | checked before the transaction only, as each start by hand on main |
| `started_by` | writes `worker` | writes `person` |

A fire by hand does not take the grant lock. A failed check of a fire gives a `*job.DeliveryStateError` from the store, and the trigger manager maps it to `trigger.ErrVersionProcessed` (the row is `started`), `trigger.ErrDeliveryPending` (the row is pending) or `trigger.ErrVersionMismatch` (another final version). A changed trigger gives `trigger.ErrNotFound` or `trigger.ErrDisabled`, or `trigger.ErrVersionMismatch` for another source. So the second one of two people who fire at once gets 409 `trigger.version-processed`. `job.ErrDeliveryLost` goes only to the worker.

 For the worker, this closes the interval of task 2.5. A plan that is committed first stands. A grant that is revoked later still blocks the reads of that plan.

**Lock order**, the same in each transaction: the grant lock, the fence (the namespace row), `unit_state` of the source, the trigger rows, the delivery rows in the order of the trigger ID, the job rows. A transaction can skip a step, but it never goes back. This is the order of `inLockedFencedAuditedTxOf` on main, which no transaction may reverse. The job transaction of main takes the namespace row and no grant lock. So `CreateForDelivery` needs its own job transaction, which takes the grant lock first.

**The cost of the grant lock.** The lock is the advisory lock of the scope `@server`, one for the whole installation. Each automatic start waits for each grant write and each audit write of `@server`, and they wait for it. The transaction makes no call outside the database, and a process runs at most 4 tries, so the time is short. A fire by hand does not take the lock.

 In a chain A, B, C, the publication of B takes `unit_state` of B and the rows with the source B. The start of the plan of B takes `unit_state` of A and the row with the source A. They share no row that the other one waits for. SQLite has one writer, so the order matters only on PostgreSQL.

A save can commit while a publication runs, and the new delivery then holds the old values of the trigger. Check 2 and the commit find the difference and cancel the delivery with the reason `trigger-changed`.

## Proof of an automatic start

A job row alone proves nothing: a restore can bring it back, and its source kind is only a stored value. An automatic plan reads an output of another unit only when all of these are true at the read:

1. The delivery row of the trigger of the job has the outcome `started`, `started_by` is `worker`, and `job_id` is this job.
2. The source, the target and the run-as principal of the row are the producer of the read, the unit of the job and the starter of the job. All are stable IDs.
3. The trigger exists, is enabled and has the same three values.
4. The job has a live claim, and the job token or the job session of the read belongs to that claim (ADR 451 decision 1).
5. The run-as principal holds the grants, and the sharing rule matches, as for each read.

A fire by hand writes `person`, so its row never proves an automatic start. A restore clears `started_by` of each row, so a restored job reads nothing, also when it was running at the time of the backup. A person starts a new plan.

## Results of one try

The delivery worker is the only writer of the audit entry of an automatic start. Today the job service writes its own denial for a freeze (`recordFrozen`, `writeDenial`, `recordRefusal` in `pkg/job/service_start.go`), also when it cannot read the freezes. With a retry this gives one entry for each try. So the service method `StartForDelivery` shares the planning code with `Start` but writes no denial. It returns the refusal, and `DeliveryStore.End` writes the outcome and the one entry.

| Result | Outcome | Reason in the row and in the entry | Next try |
| --- | --- | --- | --- |
| The job is stored | `started` | none, the row names the job | none |
| `job.ErrCheckUnavailable`, checked before each row below | stays `pending` | `unavailable` in the row, no entry | after the wait |
| `trigger.ErrRunAs`, `job.DeniedError`, `identity.ErrDenied` | `refused` | `trigger.run-as-denied` | none |
| `runner.ErrPoolRequired` | `refused` | `runner.pool-required` | none |
| `job.ErrFrozen` (a freeze does not stop a plan today, so this row is a second layer) | `refused` | `job.frozen` | none |
| `job.ErrFreezeDamaged`, `job.ErrTooManyFreezes`, `job.ErrNoFreezeStore` | `refused` | `job.freeze-unreadable` | none |
| `job.ErrPolicyDenied`, `job.ErrGateEnforced` | `refused` | `job.policy-denied`, `job.gate-enforced` | none |
| `job.ErrUnsupported`, `job.ErrInvalid` | `refused` | `job.unsupported`, `job.invalid` | none |
| `job.ErrKeyConflict` | `refused` | `job.key-conflict` | none |
| The row or the trigger is corrupt | `refused` | `trigger.delivery-corrupt` | none |
| `job.ErrUnitGone`, `job.ErrUnitOutsideFence`, `trigger.ErrUnitGone`, `trigger.ErrNotFound` | `canceled` | `unit-gone`, `trigger-gone` | none |
| `trigger.ErrDisabled`, or another source, target or run-as principal | `canceled` | `trigger-changed` | none |
| A newer final version at the commit | `superseded` | none, the row names the newer version | none |
| `job.ErrLimit` | stays `pending` | `job.limit` in the row, no entry | after the wait |
| A failed read or write of a store, a timeout, a failed read of the freezes, a failed write of the audit entry | stays `pending` | `unavailable` in the row, no entry | after the wait |
| An error that the table does not name | stays `pending` | `internal` in the row, no entry | after the wait |
| 24 hours after the publication | `expired` | the code of the last try, or `not-tried` | none |
| `namespace.ErrFenced` | no change | none | the installation that holds the namespace tries |

A manual lock or a busy unit is not in the table. The job service stores the job, and the job waits (`job.WaitLocked`, `job.WaitUnitBusy`).

The unit limit is 16 open jobs and the namespace limit is 1000 (`pkg/job/gate.go`). A full limit ends when open jobs end, and the backlog of other units can fill the namespace limit. So the delivery waits, with the same waits and the same end after 24 hours as in an outage. The row stores which limit is full and its value, and the trigger shows both.

**The actor of the entry.** `started`, `refused` and `expired` name the run-as principal as the actor and the trigger as the cause. When the server cannot resolve that principal, the entry names the same actor as the refusal of the dispatcher does today, and no value from the row. A cancel names the person who saved, deleted or restored. An entry holds the trigger ID, the version ID, the target unit, the reason code and, as the configurer, the stable ID of the last saver of the trigger (ADR 369 decision 7). An entry has no configurer when the trigger is gone or corrupt, and the one entry of a restore for a namespace has none. It never holds a name, an error text or a value of the state.

**A corrupt row.** The worker ends it as `refused`, writes one entry in the namespace of the fence, and continues with the next row. There is no route that resumes it.

## Saves and deletes

| Change | The pending delivery | Reason |
| --- | --- | --- |
| A save with another source, another run-as principal or another `enabled` | canceled in the transaction of the save | `trigger-changed` |
| Any other save, for example by another person | kept | - |
| Delete of the trigger | canceled in the transaction of the delete | `trigger-gone` |
| Delete of the target unit, or a forced delete of the source unit | canceled in the transaction of the delete | `unit-gone` |
| Move of the target or the source to another namespace | canceled in the transaction of the move, because no trigger follows across namespaces | `unit-gone` |
| Rename of a unit or of the namespace | kept, the row holds stable IDs | - |
| Delete of the namespace | the rows go with the namespace | - |
| Disable or delete of the run-as principal | kept, the next try refuses it | `trigger.run-as-denied` |

A version that was canceled does not come back when the trigger is switched on again.

## Fire a version by hand

`POST .../triggers/{trigger_id}/fire` takes an optional `version`. Without it, the fire works as today and does not change a delivery. The version is part of the default idempotency key (`ManualKey`) and of the request hash. So a fire of another version in the same minute is another job, and the same `Idempotency-Key` with another version gives `job.ErrKeyConflict`. With it, the plan still runs as the caller, with the checks of the caller and of the last saver. The transaction that creates the job also sets the delivery of this trigger and version to `started`, with the job ID. The server looks for the key before it checks the version and the delivery. So a retry with the same `Idempotency-Key`, and a double click of one person in one minute, both get the first job and not 409. A later fire of the same version, or a fire of another person, gets 409 `trigger.version-processed`. A replay changes no delivery. When the trigger has no delivery for the version, for example because it was saved later, the transaction writes the row.

The server accepts the version only when all of these are true:

- The caller holds `unit:read` on the source. If not, the answer is 404, as for an unknown trigger.
- The version is the last final version of the source, or the restored version of the source while the source has no lock and no newer version.
- The delivery is not `started` and not `pending`.

The fire starts one plan, for the trigger in the path. It never starts the other followers.

## Backup and restore

- The portable backup holds the deliveries. The staged check of the restore applies the rules of a row, as it does for the triggers.
- The restore clears `started_by` of each row.
- The restore ends each `pending` row as `canceled` with the reason `restored`. It writes one audit entry for each namespace, with the count. The actor is the person who asked for the restore.
- The restore clears the final version of each unit, so a later release makes the same version final again. To stop a second start, the restore writes the version into the new column `unit_state.restored_version_id`. The publication writes no delivery for a version that equals it. The rule uses the version ID, never the serial number.
- So a version that came from a backup starts no follower on its own, also when its delivery row is no longer there. A person fires it by hand. The next new version starts the followers as usual.

## Retention

A `started` row stays as long as its job. No code deletes a job today. A change that deletes jobs must delete the row in the same transaction. A row with another outcome stays for 30 days, which is more than the 24 hours of a delivery. The newest row of a trigger that exists always stays, because the trigger shows it. Each publication deletes the oldest rows of its namespace with another outcome than `started` that are past the 30 days, also of deleted triggers and of other sources. It deletes at most 100 rows, or the number of rows that it writes when that is more. On PostgreSQL the statement skips a row that another publication locks (`FOR UPDATE SKIP LOCKED`), so two publications cannot wait for each other. The partial index for deletion leaves out the `started` rows. The check for the newest delivery includes every outcome. In a namespace with no publication, old rows can stay longer, but their number does not grow. The audit entry stays when the row goes.

**Agent decision for the newest delivery.** Use the greatest `published_at_ms`. For equal times, use the greatest version ID in byte order, as the notification delivery list orders IDs for equal times. This gives retention and `LastDelivery` the same answer on both stores. An ID breaks a tie. It does not show the order of commits within a millisecond. An ordered index costs one entry per delivery. Without it, the PostgreSQL plan for the check of one live trigger scanned the table with 10,000 started deliveries.

## Notification of an outage

- A full job limit counts as an outage here. The summary says "waits: job limit reached" with the limit for that reason.
- A failed try that ends 20 minutes or more after the first failure of the outage appends one notification of the new type `trigger.delivery-delayed`, in the transaction that stores the wait. A delivery that expires with no notification appends it at the expiry.
- The dedupe key is the trigger ID and the start of the outage. A newer version takes over the start of the outage and the mark of the notification from the row that it supersedes. So there is one notification for each trigger and outage, also when the source applies many times. There is none after the recovery.
- The present subscriptions route it. The object is the target unit. The summary names the target and the trigger ID. It never says that a source exists by name or by ID.
- The attribute `sourceUnitId` holds the source for the check of the reader only. `notify.Reader` checks `unit:read` on the target and on the source. It refuses when the attribute is missing or names no live unit of the namespace. The JSON of a sink leaves this attribute out.
- The append calls `Notification.Fit`, so a notification never fails the write of the wait.

## Activation

One pull request adds the publication to the state write, starts the worker in each server and removes the two refusals of a follows start, as the last step of task 2.4. The same pull request proves an allowed and a refused read of a source output, so no automatic plan starts that can never read its source. There is no switch: a server with a trigger store always runs the worker, and `NewServer` fails when a part of it is missing. Before it, the stores have the tables and pass the conformance suite, and no production code writes a row. So an upgrade finds no old delivery.

## Risks

- A state write takes longer with many followers. The round-trip budget of the state write in `internal/servertest/roundtrips_test.go` shows the change.
- An outage or a full job limit of more than 24 hours ends deliveries. The trigger shows `expired`, and the notification comes before that.
- A change freeze does not stop the plan of a follower, because a plan changes nothing. An apply of that plan is refused as usual. A freeze that the server cannot read stops the plan, see the table.
- A stored row that no longer validates must start nothing.

## Contract

Times are Unix milliseconds in the store and RFC 3339 in UTC in the JSON, as in the jobs API.

**Ports in `pkg/trigger`.** `DeliveryStore` is part of `trigger.Store`, so a store without it does not compile. An embedder must keep the state, the triggers, the deliveries, the jobs and the audit log of a namespace in one database. The conformance suite proves it with a rollback.

```go
type DeliveryStore interface {
	// DueNamespaces returns up to limit namespaces with a due delivery, after
	// the namespace after, in ID order, and continues at the first one. Each
	// value holds the ID, for the next call, and the name.
	DueNamespaces(ctx context.Context, after namespace.ID, limit int) ([]DueNamespace, error)
	// Claim takes the oldest due delivery. It returns ErrNotFound when none is
	// due, and namespace.ErrFenced.
	Claim(ctx context.Context, fence namespace.Fence) (ClaimedDelivery, error)
	// Wait stores the reason of a failed try and the time of the next one, and
	// appends the notification when it is due. It returns ErrDeliveryLost and
	// namespace.ErrFenced.
	Wait(ctx context.Context, d ClaimedDelivery, reason WaitReason, fence namespace.Fence) error
	// End stores a final outcome with its audit entry. It returns
	// ErrDeliveryLost, namespace.ErrFenced and audit.ErrInvalidEntry.
	End(ctx context.Context, d ClaimedDelivery, end DeliveryEnd, fence namespace.Fence, e audit.Entry) error
	// LastDelivery returns the newest delivery of the trigger, or ErrNotFound.
	LastDelivery(ctx context.Context, ns namespace.Name, id ID) (Delivery, error)
}
```

`ClaimedDelivery` has unexported fields and read methods. For `job.limit`, `Wait` also stores the limit: the argument `reason` is a value of the type `WaitReason`, which holds the code, the name of the limit and the value. New sentinels in `pkg/trigger/trigger.go`: `ErrDeliveryLost` (the claim is not live or the row is not pending), `ErrDeliveryPending` and `ErrVersionProcessed` (a fire by hand). `Writer.Put`, `Writer.PutBound` and the delete return the number of canceled deliveries.

**Port in `pkg/job`.** `Store.CreateForDelivery` has the rules and the errors of `Store.Create`, and one more argument:

```go
CreateForDelivery(ctx context.Context, j Job, dispatch *durable.StartRequest, fence namespace.Fence,
	e []audit.Entry, d DeliveryRef) (stored Job, created bool, err error)
```

`DeliveryRef` names the trigger ID, the version ID and the claim ID, and says whether a person fires. A fire has no claim ID. It returns the new sentinels `job.ErrDeliveryLost`, `job.ErrDeliveryChanged` (the trigger changed) and `job.ErrDeliverySuperseded` (a newer final version). `job.ErrCheckUnavailable` reports a check that could not read, here and in `StartForDelivery`. For a fire by hand, a check of the row or the version that fails gives the new type `*job.DeliveryStateError`. It holds the outcome of the row, the job ID, the time of the next try and whether the version is still the last one. `pkg/job` cannot name the errors of `pkg/trigger`, so the trigger manager maps the type. On each error it stores nothing. The type `*job.LimitError` wraps `job.ErrLimit` and names the limit that is full (`unit` or `namespace`) and its value.

**The other types.**

```go
// In pkg/trigger.
type DueNamespace struct {
	ID   namespace.ID
	Name namespace.Name
}

// WaitReason is why a try waits: a code, and the full limit for job.limit.
// Its constructors are WaitUnavailable, WaitInternal and WaitLimit(*job.LimitError).
type WaitReason struct{ /* unexported: code, limit, max */ }

// DeliveryEnd is refused, canceled, superseded or expired. Its constructors
// are Refused(code), Canceled(reason), Superseded(version) and Expired(code).
type DeliveryEnd struct{ /* unexported: outcome, reason, version */ }

// In pkg/job, on the service and not on Starter.
StartForDelivery(ctx context.Context, d DeliveryRef, runAs Actor, req StartRequest) (ID, error)
```

`trigger.ManualRequest` and `job.StartRequest` get the field `Version string`, empty for a fire without a version. The request hash holds it only when it is set, so the hash of each present request stays the same.

**Tables.** IDs, outcomes and codes are `TEXT`. Times and counts are `INTEGER` on SQLite and `BIGINT` on PostgreSQL.

`follows_deliveries`, primary key (`namespace_id`, `trigger_id`, `version_id`):

| Column | Meaning |
| --- | --- |
| `namespace_id`, `trigger_id`, `source_unit_id`, `version_id` | what the delivery is for |
| `target_unit_id`, `run_as_id` | the values of the trigger at the publication, `run_as_id` can be empty |
| `outcome` | `pending`, `started`, `refused`, `canceled`, `superseded` or `expired` |
| `reason` | a code of the table above, or empty |
| `limit_name`, `limit_value` | for `job.limit`: `unit` or `namespace`, and the most open jobs. Else empty and 0 |
| `job_id` | only for `started` |
| `started_by` | `worker` or `person` for `started`, and empty for each other outcome and after a restore |
| `newer_version_id` | only for `superseded` |
| `published_at_ms`, `ended_at_ms` | `ended_at_ms` is 0 while pending |
| `attempt_count`, `next_attempt_ms`, `claim_id` | the tries |
| `outage_since_ms`, `notified_at_ms` | 0 when there is no outage, or no notification |

Indexes: (`namespace_id`, `next_attempt_ms`) for the pending rows, (`namespace_id`, `source_unit_id`) for the pending rows, and (`namespace_id`, `ended_at_ms`) for the rows that are `refused`, `canceled`, `superseded` or `expired`. The three are partial indexes. The index for the newest delivery holds all outcomes in the order (`namespace_id`, `trigger_id`, `published_at_ms DESC`, `version_id DESC`). A `CHECK` holds the list of outcomes and the two rules on `job_id` and `newer_version_id`. The server writes these columns itself, so the `CHECK` cannot meet a value of a trigger row.

`unit_state` gets `restored_version_id TEXT NOT NULL DEFAULT ''`. The present index `triggers_source` finds the followers.

**`GET .../triggers/{trigger_id}`** (`unit:read` on the target, as today). A follows trigger gets one more field when the caller also holds `unit:read` on the source:

```json
{"delivery": {"version": "sv-2", "state": "pending", "reason": "unavailable", "attempts": 3,
  "publishedAt": "2026-12-22T08:00:00Z", "nextAttemptAt": "2026-12-22T08:21:00Z",
  "expiresAt": "2026-12-23T08:00:00Z"}}
```

With the reason `job.limit`, `limit` holds the full limit, for example `{"name": "namespace", "maxOpenJobs": 1000}`. An ended delivery has `endedAt` in place of `nextAttemptAt` and `expiresAt`. `started` adds `job.id`, and `superseded` adds `newerVersion`. A trigger with no delivery has no field `delivery`. A caller that cannot read the source gets `"deliveryHidden": true` and no other field, and the server reads no delivery. The list route does not return deliveries.

**`PUT .../triggers/{trigger_id}`** answers with `canceledDeliveries`, a number, 0 or 1.

**`POST .../triggers/{trigger_id}/fire`** takes `version` (optional, 1 to 128 of the bytes a-z, A-Z, 0-9, dash, underscore and dot). It answers 201 as today. New errors:

| Status | Code | Sentinel | errorArgs |
| --- | --- | --- | --- |
| 400 | `trigger.invalid` | `trigger.ErrInvalid` | none |
| 409 | `trigger.version-mismatch` (NEW) | `trigger.ErrVersionMismatch` | none |
| 409 | `trigger.version-processed` (NEW) | `trigger.ErrVersionProcessed` | `job` |
| 409 | `trigger.delivery-pending` (NEW) | `trigger.ErrDeliveryPending` | `nextAttemptAt` |

A retry with the same `Idempotency-Key` gives the same job, and not 409. A refused fire goes through the shared denial limiter, because a caller can repeat it.

## Diagrams

Today: `GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` on main (from the route table and the handler body, route row internal/api/triggers/routes.go:93, handler internal/api/triggers/serve.go:137).

```mermaid
sequenceDiagram
participant C as Client
participant R as GET route
participant H as listTriggers
participant AZ as Authorizer
participant Fmanager as manager
C->>R: GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers
R->>AZ: unit:read (ScopeAuthorized)
R->>H: listTriggers
H->>Fmanager: List
H-->>C: answer
```

After this change:

```mermaid
sequenceDiagram
participant W as State write
participant S as SQL store
participant D as Delivery worker
participant J as Job service
W->>S: final version and one pending row per follower
D->>S: claim one due row
D->>J: StartForDelivery
J->>S: job, audit entry and outcome in one transaction
```

The states of a delivery:

```mermaid
stateDiagram-v2
[*] --> pending: final version
pending --> pending: outage or full job limit
pending --> started: job stored
pending --> refused: rule
pending --> canceled: save, delete, restore
pending --> superseded: newer version
pending --> expired: 24 hours
refused --> started: fire by hand
canceled --> started: fire by hand
expired --> started: fire by hand
```

Modules that the change touches, and their imports on main:

```mermaid
flowchart LR
P1[pkg/trigger/triggertest]
P2[pkg/outputshare/outputsharetest]
P3[pkg/job/jobtest]
P4[pkg/store/storetest]
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| reliability | 0 | extra plan jobs per duplicate version event | follows trigger fan-out |
| reliability | 0 | final versions with a missing delivery after a crash | the state write |
| fairness | 1 | round that a full namespace can delay another namespace | the delivery worker |

## Threat model

Data flow and trust boundaries:

```text
state write -> delivery rows -> delivery worker -> job service -> source output read
fire route -> trigger manager -> job service
backup file -> staged check -> delivery rows
```

Each row names the guard of one layer. The hostile test sends its input straight to that layer. The test must fail when the guard is removed.

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Fire route | T | A version ID carries a path or control characters. | boundary check | The handler allows the listed bytes and 128 of them. | Send `../x`, a line break and 129 bytes to the handler. |
| Trigger manager | T | A caller of the manager skips the route. | boundary check | The manager checks the same bytes again. | Call the manager with the same values. |
| Fire route | I | A caller learns the versions or the applies of a source that it cannot read. | authorize at point of use | `unit:read` on the source before the first read of a delivery. | Fire and read without that grant. The answer holds no delivery field and the store sees no lookup. |
| Delivery row | T | A restored or changed row names another namespace, target or principal. | boundary check | Checks 1 and 2 of a try. | Change one field at a time. No job starts, and one entry is written. |
| Commit | E | The binding or a grant changes after the checks of the try. | authorize at point of use | `CreateForDelivery` checks the trigger, the principal and the grants on the target and on the source again. | Pause before the commit, then rebind, disable and revoke each grant, on both stores. |
| Try | D | A short outage ends the delivery for good as a refusal. | fail closed and record | `job.ErrCheckUnavailable` comes first in `classify`. | Fail each read of a try one time. The row stays pending with no entry, then it starts. |
| Fire route | T | The key of one version returns the job of another version. | limit | The version is in the key and in the request hash. | Fire v1 and v2 in one minute, and with one `Idempotency-Key`. |
| Commit | T | A worker with an old claim commits. | limit | The claim ID and `pending` in the same transaction. | Claim twice, then commit with the first claim. |
| Commit | T | An older version starts after a newer one. | limit | The final version is compared in the same transaction. | Pause before the commit, then publish a newer version. |
| Delivery table | T | Two workers or a repeated release start two plans. | limit | The primary key and the outcome. | Publish the same version twice after the key of the job is 25 hours old. |
| State write | D | A corrupt trigger row stops every state write of the source. | limit | The statement decodes nothing. | Store a row with bad values for one follower. The state write passes and the other followers start. |
| Worker | D | One namespace takes all the tries. | limit | One delivery for each namespace in a round. | 1000 due rows in one namespace and 1 in another. |
| Worker | D | An outage or a full limit makes endless tries. | limit | 24 hours, and the listed waits. | Fail each try with a controlled clock and count the tries. |
| Worker | R | A refusal has no record, or one for each try. | fail closed and record | The outcome and the entry are one transaction, with one writer. | Fail the audit write. The row stays pending. Then recover and count one entry. |
| Notification | I | A person who cannot read the source learns of it. | authorize at point of use | The reader checks both units. | Read as a person with a grant on the target only. |
| Notification | I | The text shows the source although the check of the reader fails. | contain at point of use | The summary and the JSON leave the source out. | Look for a canary ID in the summary and in the JSON of each sink. |
| Restore | T | A backup starts old versions again. | limit | `restored_version_id` in the publication. | Restore, delete the delivery row, then release the lock. |
| Restore | T | A backup holds a pending row. | fail closed | The restore cancels it. | Restore a pending row that is due. No try runs. |
| Source output read | E | A job claims a trigger start that the worker did not make. | fail closed | The delivery row, with `started_by` and the three stable IDs. | Read with a job with no row, a row of another trigger, a row with another source, target or principal, and a job of the source kind trigger whose row a person fired. |
| Source output read | E | A restored job reads with its restored row. | fail closed | The restore clears `started_by`. | Restore a running automatic job with its row, then read. |
| Source output read | E | A job reads after its claim ended. | fail closed | The live claim of the job. | Take the claim over, then read with the old token. |
| Commit of a fire | T | Two people fire one version, or a newer version arrives before the commit. | limit | The checks of the row and the version in the transaction. | Pause before the commit, then fire again or publish. One job, and 409 with the code of the table. |
| Source output read | E | An automatic plan reads with the grants of the saver. | authorize at point of use | Only the current grants of the run-as principal count. | Remove the grant of the run-as principal and keep the one of the saver. |
| Source output read | E | A saver lost its access and a person fires the plan. | fail closed | Deny on a missing, deleted or disabled saver. | Read after the saver is disabled. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| State write | The insert of the deliveries fails because the database fails. | The client repeats the state write. | No version and no delivery. |
| Claim | The worker stops after the claim. | The row is due again after 60 seconds and the wait. | One more count. |
| Commit | The answer of the commit is lost. | The next claim finds no pending row. | One job. |
| Try | A dependency is down, or a job limit is full. | After 1, 5, 15 and 60 minutes, then each 60 minutes. | `pending`, then `started` or `expired`. |
| Try | A rule refuses. | None. A person fires the version. | `refused` with one entry. |
| Source output read | The principal is missing or disabled. | No retry. Deny and audit. | The plan has no source output. |

## Runner pool required (owner decision Q43-3, 2026-12-05)

Owner decision Q43-3 of 5 Dec 2026 (ADR 407): a feature that needs the server to act is not available without runners. The API says why.

- **Check.** The service reads the pools of the namespace with `runner.PoolStore.Pools` and keeps the pools with the purpose `jobs`. When none is left, it returns the NEW sentinel `runner.ErrPoolRequired`. The check runs after the boundary check of the input and after the authorization check of the request. A caller without the action gets the existing denial, never 409.
- **Code.** The handler maps `runner.ErrPoolRequired` to 409 and the NEW code `runner.pool-required` in `internal/errcode/catalog_runner.go`. The errorArgs are `purpose` (`jobs`) and `feature` (`run-triggers`). The first change that lands adds the sentinel and the code. Each later change reuses them.
- **Why a new code.** `job.unsupported` has more causes: no code location, more than one pool, an operation with no steps. So it does not name the reason. `unit-settings.pool-unknown` is for a setting that names a pool that does not exist.
- **Structure.** One sentinel and one code serve every feature, so no feature names the cause in its own words. The check reads the pool store of the namespace only.
- **When.** The check runs at the request that sets up the feature. It runs again when the work is due, because a person can delete the last pool after the setup. A due check starts no job and writes an audit entry with the code.

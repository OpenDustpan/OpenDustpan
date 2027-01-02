## Context

Both SQL stores record the last final state version of a unit, but nothing tells its followers. No production code calls `Dispatcher.Upstream`. The dispatcher and the job starter both refuse an automatic follows start, and they keep that refusal until task 2.4 is complete.

This design adds the durable link from a final OpenTofu version to one plan for each follower.

## Decisions

1. **The delivery is the event, one row for each follower.** The transaction that makes a state version final also writes one `pending` delivery for each enabled follows trigger of the source whose delivery key fits. The same transaction records any skips (see Publication). There is no separate event that a worker must expand later, so no crash can leave half of the followers. When nobody follows, there is no row.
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

- **No event without its deliveries.** One `INSERT ... SELECT` in `publishUnitState` writes the rows. `publishUnitState` is the only writer of `unit_state` in each store, and a test proves it (`internal/store/sqlite/unit_state_queries_test.go`). The same selection accounts for every follower. A follower whose key is too wide gets a record and an audit entry, see "Publication byte budget".
- **No outcome without its record.** The type `ClaimedDelivery` in `pkg/trigger` has unexported fields. The SQL adapters make a value with a constructor that checks it, and each caller refuses the zero value. The store checks the receipt, the full claim row and the lease in the write transaction. Each method that ends a delivery from a try takes it, together with the audit entry. The other exits of a pending row are statements in the transaction of a newer publication, a save, a delete or a restore. Each writes its audit entry there, with one exception: a `superseded` row has no entry, because the state write that ends it holds the namespace row in share mode and cannot append in order. The row is the record, and it names the newer version.
- **One place for the class of an error.** The function `classify` returns the unexported type `tryResult`, whose only constructors are `refused(code)`, `canceled(reason)` and `retry(reason)`. An error that `classify` does not know gives `retry` with the code `internal`. It ends at 24 hours, so an unknown error cannot retry forever.
- **An outage is never a refusal.** Four places on main hide a failed read inside a sentinel of a refusal: `checkGates` (`job.ErrGateEnforced`), `actorOf`, `allows` and `checkService` in the dispatcher (`trigger.ErrRunAs`), `Binding.Check` (`trigger.ErrRunAs`), and `UnitNamespace` of the PostgreSQL store (`job.ErrInvalid` with `job.ErrUnitOutsideFence`). `StartForDelivery` and the check at the commit return the NEW sentinel `job.ErrCheckUnavailable` for each failed read. `classify` looks for it first, then for the cancels, then for the refusals. A changed trigger has its own result and is never `trigger.ErrRunAs`.
- **One way to start.** The activation removes `Dispatcher.Upstream` from the port. The job starter accepts a follows start only with the store receipt for a live `ClaimedDelivery`. It continues to refuse each automatic start of a schedule and of a forge event.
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

**A bad row cannot stop a state write.** Before insertion, separate the followers whose delivery keys exceed the portable byte budget below. Copy all other IDs unchanged, even malformed ones. Claim refuses malformed copied IDs. The worker refuses a corrupt trigger when the copied IDs are valid. Keep `ON CONFLICT DO NOTHING` for duplicate keys. It cannot handle an oversized index entry.

### Publication byte budget (agent decision for 2.4.9)

**Evidence.** Use the `namespaces`, `triggers` and `follows_deliveries` tables with their constraints and indexes from both stores' `0168_baseline.sql` at ca1fb45 (#6131) and 4a6feb7 (#6198). On PostgreSQL 16.2, UTF-8, 8192-byte blocks, make a namespace with ID `ns-` plus 20 letters. Insert one enabled follows trigger with short unit IDs. For its ID take the first T bytes of the joined lowercase MD5 hex strings of the decimal integers from 0, with no separators. In a fresh transaction per case, insert a pending delivery by selecting the namespace, trigger, source, target and run-as IDs from that row. Use `sv-` plus 20 letters, publication time 1, empty unused strings, zero counters and conflict ignore.

| T in bytes | Trigger | #6131 delivery | #6198 delivery |
| --- | --- | --- | --- |
| 65 or 2636 | fits | fits | fits |
| 2640 | fits | fits | latest index fails |
| 2648 | fits | primary key fails | primary key fails |
| 2700 | primary key fails | no input | no input |

Both delivery failures gave SQLSTATE `54000`, 2712 bytes against a B-tree limit of 2704. For the same latest-index failure, map each successive three hex digits to U+4E00 plus their numeric value, for 880 characters (2640 bytes). A repeated letter 5000 times fit both tables through compression. A 3000-byte noisy target failed at `triggers_unit` already. A 5000-byte noisy run-as ID fit both tables. Neither target nor run-as is in a delivery index. SQLite 3.53.1 accepted all these widths. Its `length(text)` gave 1400 for 1400 copies of é, while the BLOB length gave 2800 and counted all three bytes of an ASCII letter, NUL and another letter.

**Rule.** Use UTF-8 bytes on both stores. Use PostgreSQL `octet_length` and SQLite `length(CAST(id AS BLOB))`. In the fenced state transaction use the checked namespace ID (N), source unit ID (S) and final version ID (V). Match enabled follows rows by the fenced namespace ID, its current name in `source_namespace`, source tool and stable source ID. Never derive the fence from a follower. Measure the stored trigger ID (T) before any delivery insert. Use wide integer arithmetic. Let A4 and A8 round up to multiples of 4 and 8.

- The source index fits by construction. `namespace.ParseID` and `graph.Unit.Validate` allow 100 bytes each for N and S. The due and ended indexes add only a timestamp to N.
- Require `A8(A8(A4(8 + 4 + N) + 4 + T) + 8 + 4 + V) <= 2704`. This covers the primary key and the wider latest key. Reserve 8 bytes for the tuple header, 4 per text header, alignment before the trigger ID and timestamp, 8 for the timestamp and final padding. All keys are non-null. With N and V both 23 the limit is 2624 bytes. Even N = 100, T = 64 (`trigger.MaxIDBytes`) and V = 128 (`trigger.MaxVersionBytes` for an Applied event) fit. Server-generated workspace versions use `ident.NewID("sv-")`.
- Skip only a key over this budget. Do not validate semantics here, truncate, hash or substitute an ID. A 65-byte trigger ID, a bad target (`graph.Unit`, 100 bytes) or a bad run-as ID (`identity.ParsePrincipalObject`, 64 bytes when present) alone never causes a skip. An invalid state write or fence still fails.

This assumes standard 8 KiB PostgreSQL B-tree v4 pages and UTF-8 SQLite. The budget gives up some malformed keys that fit with short headers or compression. The same decision works on both stores without a compression test. Smaller pages, engine limits on whole rows and storage failures are outside this guarantee. A Go constructor cannot constrain restored SQL rows. See PostgreSQL 16, “B-Tree Indexes” and “TOAST”, SQLite “Built-In Scalar SQL Functions” (length), and ADRs 250, 267 and 362.

**One record per source with skips.** Under the existing lock order, partition one snapshot of matching rows. A concurrent save must not change the set between the insert and the count. Keep supersession independent of this filter. The table `follows_skips` has one row for each source unit, with the primary key (`namespace_id`, `source_unit_id`). It holds the version ID, the count of skipped followers, `publications` (how many publications with a skip no audit entry reports yet), `first_skip_ms` (the store time of the first of them) and `reported_at_ms` (0 until the report). The reason is the constant `trigger.delivery-key-too-wide` in the code.

- A publication with a skip writes the row in its transaction. For another version than the stored one it replaces the version and the count, sets `reported_at_ms` to 0, and sets `publications` to 1 and `first_skip_ms` to the present after a report, or raises `publications` by 1 before one. For the stored version it changes nothing. So a repeat of a publication, also after a lost commit reply, adds nothing.
- A repeat must reuse the committed decision before reading a changed follower set. A new version selects afresh. A failed insert or record write rolls back the whole publication. Propagate a sanitized failure and allow the normal state retry.

**An operator reads the skip in the audit log.** The state write holds the namespace row in share mode and cannot append in order, so the delivery worker reports the skip. `DeliveryStore.ReportSkip` takes the row of one source with `reported_at_ms` 0 in the fenced namespace, sets `reported_at_ms` and appends one audit entry in one transaction. `DueNamespaces` does not change: `SkipNamespaces` is its own statement, so a record that waits for the limiter does not keep the worker busy. `DeliveryStore.UnreportedSkips` lists the source unit IDs of such rows of a namespace, the oldest `first_skip_ms` first and at most 50. Once in each minute the worker reads the namespaces with such a row and then the rows of each. A normal round of deliveries does not read them. A report does not count as work for a round, and an error of a report does not stop the claims.

A person who writes state can repeat the skip with each new version. So the worker asks a denial limiter of the shared type `denylimit.Limiter` before it reports a source (ADR 382 decision 3). The key has the namespace as its principal, and the source unit ID and the reason. The worker has its own instance for these keys and ignores the counts `Suppressed` and `Flush` of a decision: a call that gives no write is only a second question about the same record, and `publications` is the exact count. The limiter works for each process, so two servers can each write one entry in a window. With more than 64 sources of one namespace in a window, the others wait longer. When the limiter gives no write, the worker leaves the record unreported, and `publications` keeps the count in the database. The next report carries it, also after a restart of the server. When the append fails, the worker calls `Limiter.Release`.

- The entry is `denied`, with the subject `system`, the action of an automatic start and the reason `trigger.delivery-key-too-wide`. The object is the source unit with its stable ID, and `Version` is the last version with a skip. `Changes` holds `skipped-followers` with the count for that version, and `publications` with the number of publications since the last report.
- It names no follower: no trigger ID, name, sample or driver error. The present permission to read the audit log of the namespace covers it.
- **The repair.** Only damage or a direct change of the database makes such a trigger, because each route refuses a trigger ID over 64 bytes. For the same reason no route can save or delete it. So `docs/guides/follows-triggers.md` names the reason and tells the operator to find the row in the database, with a statement that selects the triggers with an ID over 64 bytes and shows their target unit ID, and to delete it there. It also says that a backup made before this repair does not restore, because the staged check refuses such a trigger. The page gives the statement for each store.
- A failed append or update rolls back both, and the next round tries again. A skipped row has no try, no delivery and no outcome. Do not expose the record through a trigger read or report a start.

**The life of the record.** The table has at most one row for each source unit, so it needs no cleanup by age. No record goes unreported:

- The delete of the unit and its move to another namespace append the entry of an unreported record in their own transaction, in the namespace that the unit leaves, and then delete the record. They do not ask the limiter, because a unit goes one time.
- No code deletes a namespace today. A change that adds this delete must append the entry of an unreported record first when the audit log stays.
- The portable backup holds the table. The staged check refuses a row with a bad ID, a count below 1 or a negative time. The restore keeps the rows, and the worker reports the unreported ones. A record starts no follower.
- A failover moves the table with the database. The installation that holds the namespace reports.

**Cost.** The source index `triggers_source` finds the followers (default limit 50). The partition adds byte counts and at most one write of a skip record to the delivery insert, supersession and existing cleanup.

**Test plan for 2.4.9 (pending).**

- Extend `TestFollowsDeliveryPublication` on both stores through unlocked finalization, single-workspace restore, forced and normal release. Use fixed times and two good neighbors. Vary one field at a time.
- Cover maximum valid IDs, 65 bytes, 2624 and 2625 at N = V = 23, a longer valid version with the same T, both failing widths above, multibyte text, compression, and bad target and run-as IDs. Remove the filter to reproduce each index error and replace byte length with character length to miss the multibyte case.
- Check exact unchanged IDs and two pending rows for a skip, three for a storable corrupt row. Check one row with the count even for multiple skips, one audit entry with the fixed reason for each report, and one fenced `trigger.delivery-corrupt` refusal entry only for each corrupt delivery tried.
- Check every field and error in both namespace directions with distinct canaries. Assert no job, dispatch or success metadata for either bad case.
- Race a save against selection, repeat after a lost reply and inject record and delivery failures. Verify rollback and retry without duplicates.
- With a stale fence or wrong owner or claim, require the existing denial before follower lookup and no publication. Disabled and foreign rows contribute nothing. Repeat with a restored row, a reused namespace name and a mismatched source namespace. Keep manual fire, schedules and worker retries outside publication.

## One try

The worker runs in each server process and asks for work every 5 seconds, as the notification dispatcher does. It takes only namespaces that the fence of this installation covers.

**Agent decision for the oldest due row.** Follow `ClaimNotificationDeliveries`. Use the earliest `next_attempt_ms` up to and including the store time. Break ties by trigger ID, then version ID, both in ascending byte order. Restrict the search to pending rows of the stable namespace ID from the checked fence. [PostgreSQL](https://www.postgresql.org/docs/18/sql-select.html#SQL-FOR-UPDATE-SHARE) skips locked rows so one busy row can wait for another round. [SQLite](https://www.sqlite.org/lang_transaction.html) takes its write lock at `BEGIN IMMEDIATE`.

`TestFollowsDeliveryDue` checks the selection in both stores. `TestFollowsDeliveryUpdate` checks the conditional write, replay and rollback. As in `MoveTriggerNextSlot`, compare the stored values again at the write. `ClaimFollowsDelivery` requires the namespace and the failover version of the fence, the same pending `DeliveryClaimRow` and a due time at or before the store time. It replaces the claim ID, increments the count and sets the next try from the validated proposal. A change to any field of the claim snapshot gives zero updates.

Task 2.4.1 still needs to call both statements in one fenced transaction. Lock the candidate with `LockDueFollowsDelivery`, validate it and compute the proposed claim before the write. Require exactly one changed row and successful commit before issuing a receipt. Selection alone gives no authority to start a job.

**The 61-minute rule comes later.** The statements of this slice take a row as due only when its next try is at or before the store time. They do not have the rule of the section "Fire a version by hand" for a try that is planned more than 61 minutes ahead. Task 2.4.1 adds it to each statement. No production code calls the statements before that task.

**Agent decision for the wait write.** As in `ClaimFollowsDelivery`, repeat the claim snapshot check in the update. `WaitFollowsDelivery` requires the namespace and the failover version of the fence, a pending row with the same nonempty claim ID, and a store time before the publication deadline. Use the retry time from `ClaimedDelivery.RetryAtMS` (#6067). The retry must be in the future and no later than the fallback time set at claim. The two times can coincide at the 24-hour deadline. The update clears the claim ID, keeps the attempt count and records the reason from “Results of one try”. The first failure starts the outage. Later failures keep its start and notification mark even when the reason changes. A wait writes no audit entry.

`TestFollowsDeliveryWait` covers the statements on both stores. Task 2.4.1 still needs to check the original receipt and live lease against the locked row with the store clock, then require exactly one update in the fenced transaction. Task 2.4.7 must append and mark a due notification in that transaction. The fallback time alone proves no lease.

**Agent decision for expiry on selection.** Follow `trigger.ID.ClaimDelivery` (#6067) and the results table below. The private statement `ExpireDueFollowsDelivery` ends a pending row only when both the next attempt and the publication deadline have arrived. It preserves the try count and the last wait reason and limit. With no recorded reason it returns `not-tried`, including when a worker stopped before recording a result. The statement returns the reason it wrote so the audit can use the same code.

`TestFollowsDeliveryDueExpiry` exercises both stores with the same audit lock as `RefuseCorruptDelivery`. The test has no principal or trigger record and covers only the fallback audit. Task 2.4.1 still needs to validate the locked row, distinguish corruption from a failed read, resolve the actor and configurer and append the entry in the same transaction. Expiry with a live receipt uses a separate path.

**The refusal of a damaged row in this slice.** The private store helper `CorruptDeliveryEntry` builds an entry with the fenced namespace as the object and `system` as the actor. It does not yet follow the section "What the entry of a damaged row says": it names no trigger, no version and no damaged part. Task 2.4.3 gives it the row, the trigger and the principal. `TestFollowsDeliveryCorrupt` checks that the terminal write and the denied entry succeed or fail together. The helper assumes that its caller has already found the damage. No production code calls it before that task.

**Agent decision for a damaged history.** The claim row holds no reason, limit, starter or end time, so `trigger.ID.ClaimDelivery` cannot see that one of them is damaged. The expiry statement refuses such a row and changes nothing. The aged row would then stay the oldest one, and each later round would select it again. So `refuseBadHistory` checks these columns of the locked row before `ClaimDelivery`, for a row of any age. It ends a bad row as `refused` with one `trigger.delivery-corrupt` denial in the same transaction. `TestFollowsDeliveryBadHistory` puts a valid row behind each bad one on both stores. The expiry statement keeps its own conditions and does not rely on this check. This check does not cover the two times of the outage. The expiry and the refusal clear both, so a bad value stops no delivery, but it can suppress or misdate the notification of task 2.4.7. The check of the whole row in task 2.4.3 covers them before that task uses them.

**Agent decision for the namespace round.** Follow the page bound of `namespace.Service.PageNamespaces` (1 to 1001). Start after the last stable ID even if it has gone. Wrap once in byte order ([PostgreSQL C](https://www.postgresql.org/docs/18/collation.html), [SQLite BINARY](https://www.sqlite.org/datatype3.html#collation)). For each namespace, check whether any pending delivery is due at or before the store time. The `follows_deliveries_due` index supports this check. Return only the ID and current name. A delivery without a matching ID cannot select a namespace. Return only the namespaces whose primary installation is this one. The fence refuses a claim in another namespace, so it must not use a place in the round. A namespace with a damaged ID or name gets no turn and does not stop the others. The page counts it, and its cursor moves past it. The worker of task 2.4.9 logs a count above zero. A malformed delivery still needs the checks in 2.4.3. This private read takes no lock on a delivery. Before claiming, the worker must check the fence against the same ID and select a due row under lock. Task 2.4.1 still needs the port and its suite.

**Fairness.** A round takes at most one due delivery from each namespace. The next round continues after the last namespace of the round before. A process runs at most 4 tries at the same time. So a namespace with 1000 due deliveries delays another namespace by one round. A round that found work is followed by the next round at once, and the 5 seconds count only after a round with no work.

**The claim.** In one fenced transaction, `Claim` locks the oldest due pending row of that namespace and validates it before any other lookup. For a valid row below the age limit, a conditional update sets a new `claim_id`, adds 1 to `attempt_count` and sets `next_attempt_ms` to the time of the claim plus 60 seconds plus the wait of this try. So a worker that stops needs no cleanup: the row is due again at that time. The count changes only at the claim. A try has a timeout of 45 seconds, which is less than the 60 seconds of the claim, and nothing renews a claim. The next try is never later than 24 hours after the publication, or the end of the claim when that is later. So a row does not stay `pending` for a long wait after its end. All times come from the clock of the store.

**Agent decision — keep the original claim.** Follow the claim rules proposed in #6067 and the table in #6131. A domain caller can propose a claim with a time of its choice. Only the store can issue a receipt. In the adapter, keep a private concrete value with the root store that issued it and an immutable copy of the exact `trigger.ClaimedDelivery` from the successful update. This includes the private `claimedAtMS` sampled by the store and the full post-update `DeliveryClaimRow`. Release it only after commit. The worker passes that receipt unchanged in the automatic `job.DeliveryRef` through planning to the store. Use a job-side interface for the opaque receipt. The adapter must assert its own exact private value type and issuer before using the enclosed claim. Never call a caller-supplied check method. This keeps `pkg/job` independent of `pkg/trigger` and needs no column or time accessor.

The issuer is the root store (`Store` of each SQL adapter), and not the value that `Triggers()` or the job port returns, because each call makes a new one. Both ports hold the same root store, so both accept the same receipt. A receipt of another store is refused.

Assume one root store for the life of a try. A restart loses the receipt and costs the remaining lease and wait. Another worker claims afresh when due. The capped `next_attempt_ms` can be the same for different claim times. Never derive the time from it, accept a client timestamp, or rebuild the claim at start, retry or commit. Compare the receipt with the worker's snapshot and all corresponding request fields, including the stable source, target and actor IDs. Reject missing, mixed, zero or foreign proof before protected lookups. A receipt proves no grant.

The Amazon SQS Developer Guide sections on receipt handles and visibility timeout give a precedent for proof per receive. Here the lease is fixed. Follow the OWASP Authorization Cheat Sheet section “Validate the Permissions on Every Request”. A retry checks current rights again. Operators see one reason for a corrupt delivery. They need no receipt or raw diagnostic.

**Private job service path.** The server must bind the delivery check to the original receipt and snapshot. The service passes the fence and the expected selection to the check. It checks again after planning, before it returns a stored job and before each attempt to create a job. A restore during planning cannot replace the original fence. These service checks leave an interval before the store commits. Automatic starts stay closed until the store checks the locked row, the clock and the current authority in the same transaction as the write.

**The checks of a try**, in this order. Each check that fails stops the try before the next lookup:

1. Before planning, `job.Service.StartForDelivery` calls `job.Store.CheckDelivery` first. It checks the receipt against the snapshot, current fence, row and clock. `CreateForDelivery` repeats the check in its transaction before protected reads or key lookup. Use the loss and expiry rules below.
2. The trigger: it exists, validates and is enabled, and its source, its target and its run-as principal are the ones of the row.
3. The run-as principal: an enabled service principal of this namespace with the same ID.
4. Its current grants and reach for the start on the target, and for `unit:read` on the source. Both units are checked by their stable IDs.
5. The runner pool with the purpose `jobs`, and the gates of the job service.

**The commit.** `job.Store.CreateForDelivery` stores the job, the dispatch, the audit entry and the outcome in one transaction. In that transaction it checks again:

| Check in the transaction | A try of the worker | A fire by hand with a version |
| --- | --- | --- |
| The row | the live receipt and the identical pending claim row | missing, `refused`, `canceled` or `expired` |
| The trigger | exists, is enabled, and has the source, the target and the run-as principal of the row | exists, is enabled, and has the source and the target that the fire read |
| The version | the last final version of the source | the last final version, or the restored version with no lock and no newer version |
| The grants | the same enabled service in this namespace holds the start action on the target and `unit:read` on the source, under the grant lock as `PutBound` does | checked before the transaction only, as each start by hand on main |
| `started_by` | writes `worker` | writes `person` |

A fire by hand does not take the grant lock. A failed check of a fire gives a `*job.DeliveryStateError` from the store, and the trigger manager maps it to `trigger.ErrVersionProcessed` (the row is `started`), `trigger.ErrDeliveryPending` (the row is pending) or `trigger.ErrVersionMismatch` (another final version). A changed trigger gives `trigger.ErrNotFound` or `trigger.ErrDisabled`, or `trigger.ErrVersionMismatch` for another source. So the second one of two people who fire at once gets 409 `trigger.version-processed`. `job.ErrDeliveryLost` goes only to the worker.

For a worker only, after lock waits, at the final guarded write, run the original claim's `Check` with the current fence namespace, the locked row and fresh store milliseconds. Compare every claim field, including outcome, attempt count, due time and publication time. Trigger plans carry no edits. Keep the early replay for edits in `pkg/job/replay.go` out of this path. Check live proof and current authority before any key lookup or keyed result. A key alone cannot prove a start. Hold locks through commit. The lease covers this decision, which can precede commit by the time of the remaining writes. A clock rollback before the claim or a time at or past claim plus 60 seconds loses the claim, even without a successor. Loss takes precedence over publication expiry. A missing or changed row or a lost lease gives only `job.ErrDeliveryLost`, no job or success metadata, write, dispatch or audit. A missing or foreign receipt is a denial and not a loss, see "A receipt that proves nothing". Stop without `Wait` or `End`. A fence failure remains `namespace.ErrFenced`.

At or after publication plus 24 hours a matching live claim can only record expiry. Map `trigger.ErrDeliveryExpired` to a distinct `job.ErrDeliveryExpired` with no writes at creation. The worker calls `End` for expiry alone. Both `End` and `Wait` verify the same receipt and repeat `Check` under lock. Only an expiry end accepts that expiry result. Otherwise return `trigger.ErrDeliveryExpired` with no change. A wait clears the claim ID. If the lease has elapsed, the next due `Claim` ends the valid aged row with its audit in one transaction without adding a try. Neither expiry nor loss enters the generic retry classifier.

**A receipt that proves nothing.** No worker makes a try without a receipt of its own store. So a missing receipt, a receipt of another type or store, and a receipt that does not belong to the claim in the same try are denials, and each one goes to the audit log (ADR 250 decision 3). A valid receipt whose row changed or whose lease ended is the normal end of an old worker and gets no entry.

- `CheckDelivery`, `CreateForDelivery`, `Wait` and `End` check the receipt first, before a transaction. They return `trigger.ErrDeliveryProof` or `job.ErrDeliveryProof` and change nothing.
- The service that called the store records the denial: the job service for the first two methods and the delivery worker for the last two. A fault in the wiring can repeat the refusal at each due try. So both use the shared denial limiter (ADR 382 decision 3), with the namespace and the reason as the key.
- The entry is `denied`, with the reason `trigger.delivery-proof`, the subject `system` and the namespace of the fence as the object. It names nothing from the try, because the proof for it is missing.
- When the append fails, the refusal stands. The service logs the failure and gives the window back with `Limiter.Release`, so the next refusal writes the entry.
- The worker logs the error and stops the try without `Wait` or `End`. The row stays as it is and is due again at its stored time.

For the worker, this closes the interval of task 2.5. A plan that is committed first stands. A grant that is revoked later still blocks the reads of that plan.

**Lock order**, the same in each transaction: the grant lock, the fence (the namespace row), `unit_state` of the source, the trigger rows, the delivery rows in the order of the trigger ID, the skip record of the source, the job rows. A transaction can skip a step, but it never goes back. This is the order of `inLockedFencedAuditedTxOf` on main, which no transaction may reverse. The job transaction of main takes the namespace row and no grant lock. So `CreateForDelivery` needs its own job transaction, which takes the grant lock first.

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

The delivery worker requests one audit entry per recorded outcome that requires one. The store appends it in the transaction that sets the outcome. Today the job service writes its own denial for a freeze (`recordFrozen`, `writeDenial`, `recordRefusal` in `pkg/job/service_start.go`), also when it cannot read the freezes. With a retry this gives one entry for each try. So the service method `StartForDelivery` shares the planning code with `Start` but writes no denial for a rule that refuses the start. It returns the refusal, and `DeliveryStore.End` writes the outcome and the one entry.

| Result | Outcome | Reason in the row and in the entry | Next try |
| --- | --- | --- | --- |
| A missing or foreign receipt | no change | `trigger.delivery-proof` in the entry only | none for this worker |
| A lost lease or a changed row, including replay | no change | none | none for this worker |
| The job is stored | `started` | none, the row names the job | none |
| `job.ErrCheckUnavailable`, checked before each row below | stays `pending` | `unavailable` in the row, no entry | after the wait |
| `trigger.ErrRunAs`, `job.DeniedError`, `identity.ErrDenied` | `refused` | `trigger.run-as-denied` | none |
| `runner.ErrPoolRequired` | `refused` | `runner.pool-required` | none |
| `job.ErrFrozen` (a freeze does not stop a plan today, so this row is a second layer) | `refused` | `job.frozen` | none |
| `job.ErrFreezeDamaged`, `job.ErrTooManyFreezes`, `job.ErrNoFreezeStore` | `refused` | `job.freeze-unreadable` | none |
| `job.ErrPolicyDenied`, `job.ErrGateEnforced` | `refused` | `job.policy-denied`, `job.gate-enforced` | none |
| `job.ErrUnsupported`, `job.ErrInvalid` | `refused` | `job.unsupported`, `job.invalid` | none |
| `job.ErrKeyConflict` | `refused` | `job.key-conflict` | none |
| A damaged delivery in `Claim`, or a trigger in a try that does not validate | `refused` | `trigger.delivery-corrupt` | none |
| `job.ErrUnitGone`, `job.ErrUnitOutsideFence`, `trigger.ErrUnitGone`, `trigger.ErrNotFound` | `canceled` | `unit-gone`, `trigger-gone` | none |
| `trigger.ErrDisabled`, or another source, target or run-as principal | `canceled` | `trigger-changed` | none |
| A newer final version at the commit | `superseded` | none, the row names the newer version | none |
| `job.ErrLimit` | stays `pending` | `job.limit` in the row, no entry | after the wait |
| A failed read or write of a store, a timeout, a failed read of the freezes, a failed write of the audit entry | stays `pending` | `unavailable` in the row, no entry | after the wait |
| `context.Canceled` that matches no row above: the worker stops | no change | none | at the stored time, the end of the claim plus the wait |
| An error that the table does not name | stays `pending` | `internal` in the row, no entry | after the wait |
| 24 hours after the publication | `expired` | the code of the last try, or `not-tried` | none |
| `namespace.ErrFenced` | no change | none | the installation that holds the namespace tries |

A manual lock or a busy unit is not in the table. The job service stores the job, and the job waits (`job.WaitLocked`, `job.WaitUnitBusy`).

The unit limit is 16 open jobs and the namespace limit is 1000 (`pkg/job/gate.go`). A full limit ends when open jobs end, and the backlog of other units can fill the namespace limit. So the delivery waits, with the same waits and the same end after 24 hours as in an outage. The row stores which limit is full and its value, and the trigger shows both.

**The actor of the entry.** These rules apply to each outcome, except to a damaged delivery row, see "What the entry of a damaged row says". `started`, `refused` and `expired` name the run-as principal as the actor and the trigger as the cause. When the server cannot resolve that principal, the entry names the same actor as the refusal of the dispatcher does today, and no value from the row. A cancel names the person who saved, deleted or restored. A cancel that the worker makes in a try has no such person. It names the run-as principal that the trigger has now. It uses `system` when the trigger is gone or does not validate, when its run-as ID is empty, and when that principal is gone, disabled or not a service principal. A trigger with another source, target or run-as ID than the row still names its present principal, because the trigger itself is the reason for the cancel. It never uses the run-as ID of the row. An entry holds the trigger ID, the version ID, the target unit, the reason code and, as the configurer, the stable ID of the last saver of the trigger (ADR 369 decision 7). A trigger that does not validate changes only the configurer: the claim already checked the IDs of the row, so the entry still names the run-as principal, the trigger ID, the version ID and the target unit. An entry has no configurer when the trigger is gone or corrupt, and the one entry of a restore for a namespace has none. It never holds a name, an error text or a value of the state.

**A corrupt row.** Within `Claim`, distinguish invalid stored data from a failed read. Check the current fence and selection first. An absent, foreign, nonpending or no longer due row gives no authority to change it: `Claim` does not select it, and nothing ends it. Validate the selected bytes and schedule before age handling. Empty run-as remains empty for the normal binding check. Use a fresh valid claim ID distinct from the stored one before attributing `ErrInvalid` to stored data. A bad generated ID or a store failure is no evidence of corruption.

For a malformed selected row, condition the update on the exact locked key in the fenced namespace and the same due pending state. Require one affected row. Set `refused`, store end time and reason `trigger.delivery-corrupt`, clear the claim and success fields and add no try. Append exactly one denied entry with that reason, the fence namespace as the object and the actor of the next paragraph. Except for the reads that name that actor, do no trigger, principal, grant, unit, pool or job lookup for a corrupt delivery. Create no job, dispatch or notification.

**What the entry of a damaged row says.** The entry names what the server could read and says what it could not (lead, 26 December 2026).

- **The actor.** When the trigger ID of the row is valid, the store reads that trigger, and then its present run-as principal by its stable ID, in the same transaction. The entry names that principal as the actor (ADR 369 decision 7) when all of these are true: the trigger is a follows trigger of the fenced namespace and validates, each source, target and run-as ID of the row that is valid equals the one of the trigger, and the principal is an enabled service principal of the namespace.
- **No principal to name.** In each other case the entry has the subject `system`, as in a refusal of the dispatcher with no known principal. This holds for an empty run-as ID, a principal that is gone or disabled, and a trigger that does not match the row. So the entry never blames a principal that the row does not prove. The run-as ID of the row is never the actor.
- **The configurer.** The entry names the last saver when the trigger validates and matches the row. Else it has none.
- Only a failed read is an outage: it rolls back, and the row stays pending. A missing record never stops the refusal of the row.
- **The names.** `Changes` holds the trigger ID under the key `trigger`, as in an entry of the dispatcher, and `Version` holds the version ID. Each one is there only when it passes its own check. `Object` and `ObjectID` are the fenced namespace.
- **The damaged parts.** `Changes` holds one item with the key `unreadable`. Its value lists fixed words of the code in this order: `trigger`, `version`, `source`, `target`, `run-as`, `schedule`, `history`. `schedule` is the publication time, the time of the next try, the count of tries and the claim ID. `history` is every other column: the outcome, the reason, the limit, the job ID, the newer version ID, the starter, the end time and the two times of the outage. An unreadable namespace ID has no word, because no fence selects such a row.
- The entry never holds the bytes of a damaged part, a parser error, a name, or the ID of the source.

**One check of a row.** `trigger.DeliveryRow.Damaged() []DeliveryPart` in `pkg/trigger` checks all stored columns of a delivery and returns the damaged parts in the order above. It does no lookup. `Claim`, the backup, the staged check of a restore and the read route all use it, so they cannot disagree about a row. `ClaimDelivery` keeps its own checks as a second layer.

**Who builds the entries of `Claim`.** The store does, because no try exists for the worker. For a damaged row it uses the rules above. For an aged row it also reads the principal by its stable ID in the same transaction and uses the rules of "The actor of the entry". A read that fails rolls back, and the row stays pending. All other entries come from the worker through `End` and `CreateForDelivery`.

Commit both changes before returning a zero try and `trigger.ErrDeliveryHandled` (also for due expiry). This result counts as work for this round. Continue to the next namespace and revisit this one next round. Never pass it to the starter, classifier, `Wait` or `End`. On update or audit failure roll back both and return a sanitized failure without a receipt. After an uncertain commit, select again. A committed terminal row cannot be selected twice. No route resumes the corrupt delivery. This costs one turn per bad row and keeps the next follower reachable.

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

The fire writes every column of the row again, except the primary key: the source, the target and the run-as ID from the checked trigger, the times from the clock of the store, the count 0, no claim ID and no history of an earlier try. The version in the key passed its check in the handler and in the manager. So a row that was refused as damaged becomes a valid `started` row.

A try that is planned more than 61 minutes ahead is due at once. This is the rule of the change `add-schedule-triggers-due-claim` for the shared `Claim` and `DueNamespaces`. No wait is longer than the claim and 60 minutes, so only a clock that moved back or a damaged row gives such a time. A damaged time therefore cannot hide a row: `Claim` takes the row for a try when it validates, and refuses it when it does not. The rule is also in `trigger.ID.ClaimDelivery`, which today finds no work before the stored time, and in each statement that selects, claims, refuses or expires a due row.

After the clock moved back, a claim or a wait can store a next try before the publication time. This is no damage. So, for a pending row, `Damaged` and `ClaimDelivery` accept a next try above 0 and below the present upper bound, and no longer compare it with the publication time. A row that ended has 0. Do not raise the next try to the publication time, because the row would then be due again at once.

The fire starts one plan, for the trigger in the path. It never starts the other followers.

## Backup and restore

- The portable backup holds the deliveries. The staged check of the restore applies the rules of a row, as it does for the triggers.
- The restore clears `started_by` of each row.
- A refused damaged row keeps its bytes, because its IDs are part of the primary key. The staged check would refuse a backup that holds it, and a damaged row can also be pending or ended for another reason. So the backup leaves out each row that `Damaged` reports, whatever its outcome, and each row whose namespace ID names no namespace of the backup. It logs the count and writes it into the new field `omittedDeliveries` of the manifest. The restore logs that count. The row count of the table in the manifest is the count of the rows that the backup holds. The restored installation has no delivery for that version, as for a trigger that was saved later.
- The restore ends each `pending` row as `canceled` with the reason `restored`. It writes one audit entry for each namespace, with the count. The actor is the person who asked for the restore.
- The restore clears the final version of each unit, so a later release makes the same version final again. To stop a second start, the restore writes the version into the new column `unit_state.restored_version_id`. The publication writes no delivery for a version that equals it. The rule uses the version ID, never the serial number. The version ID of a stack is the digest of its checkpoint. So a later write of a stack with the same content as the restored version has the same ID, and the rule cannot tell the two apart. This has no effect while the publication writes deliveries for a workspace only. Before it writes them for a stack, the versions of a stack need an ID of their own, or the restore needs another mark.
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
	// Claim returns ErrNotFound for no work, ErrDeliveryHandled after a
	// terminal commit without a try, or namespace.ErrFenced for a lost fence.
	Claim(ctx context.Context, fence namespace.Fence) (DeliveryTry, error)
	// Wait stores the reason of a failed try and the time of the next one, and
	// appends the notification when it is due. It returns ErrDeliveryProof,
	// ErrDeliveryLost, ErrDeliveryExpired at the end of the publication time,
	// and namespace.ErrFenced.
	Wait(ctx context.Context, d DeliveryTry, reason WaitReason, fence namespace.Fence) error
	// End stores a final outcome with its audit entry. It returns
	// ErrDeliveryProof, ErrDeliveryLost, ErrDeliveryExpired for an end other
	// than expired, namespace.ErrFenced and audit.ErrInvalidEntry.
	End(ctx context.Context, d DeliveryTry, end DeliveryEnd, fence namespace.Fence, e audit.Entry) error
	// UnreportedSkips returns up to limit source unit IDs with an unreported
	// skip, the oldest first.
	UnreportedSkips(ctx context.Context, ns namespace.ID, limit int) ([]string, error)
	// SkipNamespaces returns the namespaces with an unreported skip, with the
	// rules of DueNamespaces.
	SkipNamespaces(ctx context.Context, after namespace.ID, limit int) ([]DueNamespace, error)
	// ReportSkip marks the unreported skip of the source and appends its audit
	// entry. It returns ErrNotFound for none and namespace.ErrFenced.
	ReportSkip(ctx context.Context, fence namespace.Fence, sourceUnitID string) error
	// LastDelivery returns the newest delivery of the trigger, or ErrNotFound.
	LastDelivery(ctx context.Context, ns namespace.Name, id ID) (Delivery, error)
}
```

`DeliveryTry` pairs the read-only claim snapshot with its automatic `job.DeliveryRef`. The store checks the pair on each use. Keep the original domain value in the snapshot so the adapter can compare both values without exposing a timestamp. Invalid pairs give `trigger.ErrDeliveryProof` at `Wait` and `End`. For `job.limit`, `Wait` also stores the limit: the argument `reason` is a value of the type `WaitReason`, which holds the code, the name of the limit and the value. New sentinels in `pkg/trigger/trigger.go`: `ErrDeliveryLost` (the claim is not live or the row is not pending), `ErrDeliveryExpired`, `ErrDeliveryProof` (no valid receipt), `ErrDeliveryHandled` (`Claim` ended a row and gives no try), `ErrDeliveryPending` and `ErrVersionProcessed` (a fire by hand). `Writer.Put`, `Writer.PutBound` and the delete return the number of canceled deliveries.

**Ports in `pkg/job`.** `Store.CheckDelivery` checks the receipt before the planning. `Store.CreateForDelivery` has the rules and the errors of `Store.Create`, and one more argument:

```go
// CheckDelivery checks the receipt of a worker against the fence, the row and
// the clock of the store. It changes no delivery. It returns ErrDeliveryProof,
// ErrDeliveryLost, ErrDeliveryExpired, ErrCheckUnavailable and
// namespace.ErrFenced.
CheckDelivery(ctx context.Context, fence namespace.Fence, d DeliveryRef) error

CreateForDelivery(ctx context.Context, j Job, dispatch *durable.StartRequest, fence namespace.Fence,
	e []audit.Entry, d DeliveryRef) (stored Job, created bool, err error)
```

`DeliveryRef` has private fields and separate constructors. The worker form binds the trigger, version and full claim snapshot to the receipt above. Compare the entire claim value including its private time inside the adapter. A second domain claim with an identical row cannot replace it. The manual form names the trigger and version alone, with no claim, time or receipt. Accept it only on the authorized person path. Never infer a manual start from missing proof. `CheckDelivery` refuses the manual form with `job.ErrDeliveryProof`. The adapter maps each `trigger` error of the receipt check to the `job` error of the same name, with a test for each on both stores. `CreateForDelivery` returns the new sentinels `job.ErrDeliveryProof`, `job.ErrDeliveryLost`, `job.ErrDeliveryExpired`, `job.ErrDeliveryChanged` (the trigger changed) and `job.ErrDeliverySuperseded` (a newer final version). `job.ErrCheckUnavailable` reports a check that could not read, here and in `StartForDelivery`. For a fire by hand, a check of the row or the version that fails gives the new type `*job.DeliveryStateError`. It holds the outcome of the row, the job ID, the time of the next try and whether the version is still the last one. `pkg/job` cannot name the errors of `pkg/trigger`, so the trigger manager maps the type. On each error it stores nothing. The type `*job.LimitError` wraps `job.ErrLimit` and names the limit that is full (`unit` or `namespace`) and its value.

**Field in `pkg/backup`.** `Manifest` gets `OmittedDeliveries int64` with the key `omittedDeliveries`. The key is optional and is left out at 0. The manifest is not authenticated, so the restore only logs the value and decides nothing from it. The restore refuses a negative value.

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

`follows_skips`, primary key (`namespace_id`, `source_unit_id`): `version_id`, `follower_count`, `publications`, `first_skip_ms` and `reported_at_ms`. A `CHECK` keeps the two counts above 0. A partial index on `namespace_id` holds the rows with `reported_at_ms` 0.

`unit_state` gets `restored_version_id TEXT NOT NULL DEFAULT ''`. The present index `triggers_source` finds the followers.

**`GET .../triggers/{trigger_id}`** (`unit:read` on the target, as today). A follows trigger gets one more field when the caller also holds `unit:read` on the source:

```json
{"delivery": {"version": "sv-2", "state": "pending", "reason": "unavailable", "attempts": 3,
  "publishedAt": "2026-12-22T08:00:00Z", "nextAttemptAt": "2026-12-22T08:21:00Z",
  "expiresAt": "2026-12-23T08:00:00Z"}}
```

With the reason `job.limit`, `limit` holds the full limit, for example `{"name": "namespace", "maxOpenJobs": 1000}`. An ended delivery has `endedAt` in place of `nextAttemptAt` and `expiresAt`. `started` adds `job.id`, and `superseded` adds `newerVersion`. A trigger with no delivery has no field `delivery`. A caller that cannot read the source gets `"deliveryHidden": true` and no other field, and the server reads no delivery. A source that is gone and a failed check of the access give the same answer, so the answer does not tell which one it is. The server logs the class of a failed check. The list route does not return deliveries. For a row that `Damaged` reports, `delivery` holds only the stored `state`, which the `CHECK` of the table limits to the six outcomes, and `"damaged": true`. After the refusal it also holds the reason `trigger.delivery-corrupt`. A superseded one also holds `newerVersion` when that value passes its own check, because no audit entry names it. The route never returns bytes that fail a check.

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
W->>S: final version and one pending row per fitting key and any skip count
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
| Delivery row | T | A changed row has an ID or a time that is not valid. | boundary check | The check of the locked row in `Claim`. | Break one field at a time. The row is refused with one entry, and no job starts. |
| Delivery row | T | A changed row names another valid target, source or principal. | boundary check | Check 2 of a try. | Change one ID at a time. The row is canceled with `trigger-changed` and one entry, and no job starts. |
| Delivery row | T | A changed row names another namespace. | contain at point of use | `Claim` selects by the namespace ID of the fence. | Move the row to another namespace ID. This namespace does not select it and does not change it. |
| Try | S | A caller starts a job with no receipt or with a receipt of another store. | fail closed and record | The receipt check of each store method, and the entry of the calling service. | Call each method with no receipt, another type and another store. Nothing changes. Then repeat the refusal through each service. The audit log holds one entry, and the next entry holds the count. |
| Commit | E | The binding or a grant changes after the checks of the try. | authorize at point of use | `CreateForDelivery` checks the trigger, the principal and the grants on the target and on the source again. | Pause before the commit, then rebind, disable and revoke each grant, on both stores. |
| Try | D | A short outage ends the delivery for good as a refusal. | fail closed and record | `job.ErrCheckUnavailable` comes first in `classify`. | Fail each read of a try one time. The row stays pending with no entry, then it starts. |
| Fire route | T | The key of one version returns the job of another version. | limit | The version is in the key and in the request hash. | Fire v1 and v2 in one minute, and with one `Idempotency-Key`. |
| Commit | T | A worker with an old claim commits. | limit | The receipt, full row and live lease at the guarded write. | Claim twice, then commit with the first claim. |
| Commit | T | An older version starts after a newer one. | limit | The final version is compared in the same transaction. | Pause before the commit, then publish a newer version. |
| Delivery table | T | Two workers or a repeated release start two plans. | limit | The primary key and the outcome. | Publish the same version twice after the key of the job is 25 hours old. |
| State write | D | A corrupt trigger row stops every state write of the source. | limit | Partition by indexed byte width before insertion. | Remove the filter and publish the 2640-byte case with the latest index. |
| State write | R | A follower gets no plan and nobody can see why. | fail closed and record | The skip record and the entry of `ReportSkip`. | Publish with one follower over the bound. Fail the append, then recover and count one entry. |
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

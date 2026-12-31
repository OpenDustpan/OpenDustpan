## Context

A forced restore has two duties that pull apart: give each running tool the time to save its
state, and always reach the restore. A bound for each job does not end, because each new apply
starts a new wait. So the bound belongs to the restore. The owner accepted this decision on
31 December 2026, including the marked manual lock on a Pulumi stack, the minimal durable
record for a missing job page, and stale-write fencing before forced continuation.

## Decisions

1. **Admission closure and one deadline for each restore.** The step `enter-maintenance` of a
   forced restore stores the hold and the start and end of the wait on the row of the restore,
   under the fence of the step, before its first list of the jobs. It does this also when no
   job is active. A check-only restore stores no wait. A second write keeps the first deadline
   and the stored start. The end is the stored start plus the longest applicable grace plus
   `runner.ReportTime`, on the clock of the database. A takeover reads the stored deadline and
   cannot restart the clock. Admission is closed durably before enumeration: no new start or
   dispatch passes the hold from the moment the hold commits.
2. **The longest applicable grace.** On main, this is the constant `runner.GraceChanges`, so
   the wait is `runner.SessionCancelBound`. When the grace becomes a setting of the pool, the
   change that adds it uses the longest grace that the active jobs stored at their start. No
   text of the product names a number of minutes. ADR 459 gives the numbers of today for its
   reader.
3. **The loop.** The step lists the active jobs, cancels each one that is not canceling yet,
   stores the list on the row, and lists again after 5 seconds. Cancellation is requested one
   time for each job: a job that is already canceling or ended, or that a previous restore
   canceled, gets no second cancel request. The loop ends when no job that can save its state
   is left, or at the deadline. A job that a runner does not hold ends at once and causes no
   wait. The runner of the restore renews its claim during the wait. A cancel of the restore
   ends the wait. A second forced restore does not cancel a job again and waits only for the
   rest of the bound from the first cancel; a job whose cancel is older than the bound causes
   no wait.
4. **Errors in the loop and an unavailable store.** A list or a cancel that fails while the
   database answers is not an error of the step, so it uses none of the 5 attempts of the
   operation (`durable.DefaultMaxAttempts`). Examples are a version conflict, a failed read of
   the fence and a failed audit entry. The loop tries again at the next round. At the deadline,
   the job that it could not cancel is in the warning `jobs-not-canceled`. An error of a
   database that does not answer is an error of the step, as today. After 5 of them the
   restore ends `failed` before the swap, and no live data changed. A store that does not
   answer aborts the restore before the swap: the restore never swaps while it cannot durably
   read or store its state, the hold and its evidence.
5. **A damaged row and missing ownership.** The list reads the columns `state`,
   `current_changes` and `unit_id`, and not the body. A row that does not decode counts as
   active with an unknown phase and stable unit ID: the server keeps a conservative hold and
   does not guess that the row is in a plan phase or that its cancel succeeded. With `force`,
   the step tries one time to cancel it (`job.Store.CancelDamaged`) and never waits for it. It
   returns the job as canceled only when the store confirms the end; a row that stays is in
   the warning `jobs-unreadable` and cannot become success. The warning also says that the
   backup taken before the restore holds the row, and that a restore refuses such a backup.
   A lock or an update whose job row is missing or damaged, or whose owner cannot be read, is
   also a conservative hold and never a guess.
6. **The enter after the wait.** The enter lists the jobs before its first cancel of an update
   and before its first release of a workspace lock. Before the deadline, a job that is still
   in its grace stops the enter there, and the loop goes on. So no update and no lock of a job
   is taken away in its grace. At the deadline, the enter goes on. It cancels the updates and
   the runs of the users as on main. It does not release the lock of a job whose phase changes
   the unit (`jobs.current_changes`) or whose row is missing or does not decode, for example
   after an earlier restore, also after the deadline: only a person releases the lock of an
   operation that gave no result (ADR 439 decisions 1 and 16.3). The column
   `workspaces.lock_job_id` tells which lock it is. The same is true for a Pulumi update that
   belongs to a job (`updates.job_id`): the enter does not cancel it, because that cancel is a
   release that needs a person (ADR 439 decision 17). The update keeps its stack locked, and
   its lease ends with the claim of the job, or with the higher failover version of the
   restore. A warning names each lock and each update that the enter left. A marked lock
   (decision 15) also stays. Decision 15 gives what the swap does with them. The lock of a job
   in a plan phase is released as on main.
7. **A stop in the wait changes nothing live.** On main, `touchedLive`
   (`pkg/backup/restore_service.go`) reports a restore that stored an audit event, and
   `fenceEnded` then raises the failover version of every namespace. Each lease, lock and
   token is stale after that, and a tool in its grace cannot save its state. So the events of
   the wait are in their own column, `job_wait_events`, which `touchedLive` does not read. A
   restore that recorded no enter, stored no event of a canceled update or run and has no
   maintenance flag raises no version. This is the same for a cancel, a failure and an end
   with no finish write. An abandoned wait does not advance the fence. A restore that got
   further raises the version as today.
8. **The hold.** The stored wait of a restore in the state `checking` or `applying` is the hold.
   It covers the whole installation. There is no second row to remove.
   - A phase: `checkDispatch` reads it in the query of the manual lock, which each dispatch
     already makes. It refuses each phase that changes a unit, and each phase of an OpenTofu
     job, also a plan. `tofu plan` takes the lock of its workspace, and the lock request does
     not say what follows. So a plan that dispatched would fail with 503, and a drift schedule
     pauses after 5 failed checks (ADR 263 decision 16). The plan stays `queued` with the wait
     reason `restore`. No break-glass passes the hold.
   - An update that changes a stack, and the lock of a workspace: the write transaction already
     reads the installation state in one statement before each write. These two starts read the
     hold in the same statement. No start makes a new round trip.
   - The plan of a Pulumi job and `pulumi preview` start. `tofu plan` of a person is refused. A
     save, a renewal and an end of an update that runs do not read the hold. A state write and
     an unlock by the holder of a lock do not read it either. A job in its grace can still save
     its final state.
9. **The end of the hold.** The hold ends when the row of the restore ends.

   | How the restore ends | When the hold ends |
   | --- | --- |
   | It succeeds or fails, with its finish write | at once |
   | Its instance dies | another worker takes it over after the lease of 30 seconds, and the hold goes on until that worker ends it |
   | A cancel, or a stop with no finish write | when the sweep of a worker marks the row `failed`. The sweep runs every 30 seconds |
   | No worker runs | not before a worker runs again |

   The guide gives these times. A restore that ends before the swap leaves every canceled job
   canceled and keeps the fence as it was.
10. **No start slips past the hold.** On PostgreSQL, the write of the hold takes the exclusive
    form of the write lock, as the enter does (`lockWritesExclusive`). SQLite has one writer.
    So a start that read no hold commits before the hold does, and the first list finds its
    job. Each later start reads the hold. The enter then meets no new work, so updates cannot
    use up its 3 attempts, and it never cancels an update and then goes back to a wait. The
    write waits at most 10 seconds for the writes in flight. After that, it is an error of the
    step, as for the enter. One limit stays: an OpenTofu plan that dispatched before the hold
    and asks for its lock after it fails with 503. This is one failed check of its schedule.
11. **Maintenance mode that is already on.** A cancel cannot reach a runner then, so the step
    does not wait. It names the jobs that are active. A hold that stays locked before the swap
    is in the warning `job-locks-kept` and in the audit log, and the restore ends before the
    swap without advancing the fence.
12. **The skip.** `skipJobWait` needs `force`. The API answers 400 `request.body-invalid`
    without it, and the CLI is a usage error that names `--force`. Its help says that running
    tools are killed and that their last state can be lost. The server cancels the jobs one
    time, writes an audit entry that names the person and the jobs, and sets the deadline to
    the stored start: one code path, with a wait of zero. A restore that already waits does not
    take the flag: the operator cancels it, waits for the state `failed`, and starts another
    one. The jobs stay canceled.
13. **`POST /api/dustpan/v1/maintenance/enter`.** It needs `server:maintenance`, and it never
    cancels a job. With a job in a phase that changes a unit, it answers 409 and names the
    jobs, also with `force`. It lists the jobs before its first cancel, so this refusal
    cancels no update and releases no lock. It has no hold. One race stays: a job can dispatch
    between that list and the write of the mode. The check after the write then finds it, the
    server goes back to normal mode, and the 409 names the jobs and also the updates and runs
    that the enter canceled. An installation with a damaged row in a changing phase enters
    maintenance mode only after a cancel of that job, or with a forced restore.
    Alternative that we looked at: write the mode first, list the jobs, and only then cancel.
    It does not work, because a cancel of an update and a release of a lock are writes that the
    store refuses in maintenance mode. A write path that is exempt from that check, or a move
    back to normal mode before the cancel, would weaken the mode or open the race again. Main
    has the same race for updates and locks.
14. **The change of the audit chain.** `pkg/dustpan/auditchain.go` enters maintenance mode with
    no `force` at the start of a change and at its approval. A job in a changing phase now
    refuses both. At the start, the server writes the warning of main, and the approval enters
    again. At the approval, the answer is the refusal of active work, and it names the jobs.
    The person approves again after the jobs ended.
15. **The lock after the swap, for both engines.** On main, the swap releases every workspace
    lock (`fenceRestored` on PostgreSQL, `releaseStagedWorkspaceLocks` on SQLite), and the
    updates come from the backup. The swap now sets a new lock, with a mark on the lock itself:
    the column `workspaces.lock_restore_id` holds the restore that set it, and is empty for each
    other lock.
    - **Which locks.** The swap reads the old live data and the restored data, each before the
      release. From both, it takes each workspace with a marked lock, each lock with a
      `lock_job_id` whose job row says `current_changes`, or whose job row does not exist or
      does not decode, and each lock whose ownership is not known. A marked lock is taken with
      no look at the job row: a backup can hold the same job in its plan phase. A lock that is
      only in the backup counts too, for example on a new server, and also when the old live
      data knows the end of that job: the restored state does not hold its result.
    - **Where the read happens.** On PostgreSQL in `finishSwap`, before it drops the schema
      `previous` (`names.drop`). It passes the list to `fenceRestored`, which writes the locks
      after its release. On SQLite in `releaseStagedWorkspaceLocks`, from `live` and `main`.
      Both are in the transaction of the swap.
    - **The new lock.** The swap finds the restored workspace by its stable ID, and writes
      `lock_id` (new), `lock_holder`, `lock_reason`, `lock_job_id`, `lock_restore_id`,
      `locked_at_ms` and the lock of the inventory entry. `lock_token_id` is empty. The reason
      is `a job of before the restore gave no result: restore <restore ID>, job <job ID>`. A
      lock that had a mark keeps its first restore ID and job.
    - **The holder** is the subject `housekeeping:restore`. No API and no sign-in can make a
      subject with this prefix (`refuseHousekeepingSubject`), and no credential resolves to it.
      The subject `maintenance`, which the enter uses on main, is not reserved: an
      administrator can create it, so it cannot be the holder. The holder has no grant.
    - **Two layers.** The TFE protocol sends no lock ID, and `Lock.TakenBy` is true for the old
      job, because the job ID is on the new lock. So the new lock ID protects only the HTTP
      backend. The first layer is the holder. The second layer is the mark: `TakenBy` is false
      for a marked lock, and the unlock, the state write, the declare and the finalize refuse a
      marked lock also when the subject is the holder.
    - **The release.** Only a force-unlock with `unit:write-forced`. No lease, no end of a job
      and no housekeeping ends it. A client-encrypted state has no fence, so its force-unlock
      also needs the forced-write switches of the namespace and of the workspace, as on main
      (ADR 44 decision 4).
    - **A later enter or restore.** No tool runs under a marked lock, so it is no active work:
      it stops no enter, also without `force`, and no enter releases it. The next restore keeps
      it from the old data or from the backup.
    - **A workspace with no lock.** When the restored data does not hold the ID, the warning
      `job-locks-lost` names the workspace by its stable ID and the job, and says when another
      workspace with this name exists in the restored data. The alert and the audit entry stay
      when the unit itself is missing.
    - **A Pulumi stack.** A running update that the backup holds stays `running` and holds its
      stack, as on main. When the backup is older than the update, nothing holds the stack. In
      both cases the swap sets a manual lock with a mark on the restored stack, as ADR 459
      decision 9 and ADR 213 decision 10 say. The swap makes no update, because history would
      then show an operation that never ran. A running update or any other unresolved hold in
      the old data or the backup goes through the swap for both engines.
      - **The mark.** `manual_locks` gets the columns `restore_id` and `job_id`, empty for each
        other lock. The holder and the reason are those of the workspace lock. The time is the
        time of the swap.
      - **What it stops.** Each start of an update that changes the stack, with its import and
        the restore of an old version, in the service and in the transaction of the start
        (`refuseManualLock`, `refuseStartUnderManualLock`), and also the delete, the rename and
        each new phase. A save under a lease is not stopped on main. After the swap the lease of
        an update in the backup is expired, so nobody can save under it. A preview and an edit
        of the tags pass.
      - **The old job.** On main, `LockForPhase` passes a job whose phase started before the
        lock. The backup can hold the old job as running, so it would pass. A marked lock never
        passes, whatever the clock answers.
      - **The release.** `ForceUnlock` needs `unit:manage` on main. For a marked lock it also
        needs `unit:write-forced`. The store refuses the removal of a marked lock unless the
        service says that it checked this, in the transaction that reads the lock, so a mark
        that comes between the check and the delete is not lost. `RemoveLock` refuses a marked
        lock also for its holder.
      - **One lock for each object.** The key is the kind and the ID, so a lock on the
        collection or on the namespace does not prevent the lock on the stack. When the stack
        has a manual lock in the restored data, that lock keeps its holder, reason and time,
        and gets the mark. The warning names the job. A lock that had a mark keeps its first
        restore and job.
      - **An import.** The mark also outlives the end of an import (ADR 241), whose lock is not
        in the store yet: the end of the import must not remove a marked lock.
      - **A stack that the backup does not hold** gets no lock, and `job-locks-lost` names its
        stable ID and the job, and keeps the warning, the alert and the audit entry also when
        the unit is missing.
    - Lost runners, damaged rows and failed cancellations cannot turn into success. The hold
      stays until a person examines the infrastructure and releases it with the audited
      force-unlock.
    - This applies to each restore that swaps, also with no `force`.
    - The swap returns the lists. The step stores them in its result, and the warnings, the
      alerts and the audit entries read them there.
16. **The lock of a job through the HTTP backend.** On main, `LockWithIDForJob` gets the job and
    stores none (`lockAs` writes `JobID: ""`), so only a lock of the TFE API has a
    `lock_job_id`. Without it, the enter takes the lock of a job for the lock of a person. The
    first task stores the job there too, as its own bug fix. The effect: a state write by
    another job or token of the same subject is refused (`refuseOtherBinding`,
    `lockTakenByOtherToken`). The job itself passes, because each write and each unlock of the
    HTTP backend carries the job (`workspace.WithJob`). The unlock by lock ID does not change.
17. **What the person sees.** A 423 of the HTTP backend holds the reason in `Info`. The 409 of
    the TFE API names only the holder on main. For a marked lock, `lockConflictDetail` adds the
    reason after the phrase `is locked by User <holder>`, which go-tfe reads. The CLI may not
    print this detail, so the e2e step records the text, and the guide tells where the reason
    is. The API of a workspace shows the restore ID of the mark, so a page can show a banner
    until the force-unlock. The restore sends one alert of high severity for each marked lock
    and each unit of `job-locks-lost`, also when the unit is missing. The API and the CLI name
    each job by its ID and stable unit ID, and show the unit reference when the unit exists.
    The CLI prints the line below on standard error at the first read and at each change of the
    list, and prints `(unit <stable unit ID>)` when the unit label is missing.
18. **Denied unlocks.** On main, `unlockWorkspace` of the TFE API writes a denial entry only for
    `ErrLockTokenMismatch`. It writes one for each `ErrLockedByOther` now, so a try to unlock a
    marked lock is in the audit log.
19. **Stale-write fencing before forced continuation.** The server refuses each pre-swap signed
    write after the swap: each signed result, finish, state write, lease renewal, claim
    renewal, lock request and upload of an attempt from before the swap fails with the existing
    claim or fence refusal (`job.ErrClaimLost`, `namespace.ErrFenced`), with a denied audit
    entry. A verified late outcome is authenticated, matched to its job and attempt, and
    recorded as metadata in the control table and in the audit log. It does not change the
    restored job page, the restored state or the restored history. Forced continuation stays
    disabled until this fence passes on SQLite and PostgreSQL, including the late signed result
    and state write cases. The fence runs on every write path, also when the restored data has
    no job row for the attempt.
20. **A missing job page and its durable evidence.** A missing job page is acceptable only when
    a minimal durable record survives outside the replaced rows. The record is in the control
    table `restore_job_evidence`, which the swap never replaces (ADR 72 decision 5). It holds
    the job, the attempt, the stable unit ID, the actor, the time, the last confirmed state and
    the result status. It also keeps the reference of an already accepted recovery artifact,
    empty when there is none. The restore writes the record under its fence before the swap for
    each job it cancels, waits for, leaves, or could not map, and for each job or attempt of an
    unresolved hold. When the record cannot be stored, the restore aborts before the swap; a
    missing page without a record is not acceptable. The warning `job-page-missing`, the alert
    and the audit entry stay also when the unit is missing. A verified late outcome adds an
    immutable row to `restore_job_late_outcomes` with the job, attempt, stable unit ID, actor,
    time, result status and whether the state was stored; it changes no restored history. An
    already accepted recovery artifact keeps its original authorization boundary: the restore
    does not delete it, change it, install it, copy it or widen access to it. The absent-job
    case has an explicit test.

## Structure

The deadline and the hold are one stored value, so one cannot exist without the other.
`JobWait` has unexported fields, and `NewJobWait` is the only constructor. It refuses an end before
the start and an end later than the longest bound. An unusable stored value is a wait that ended: the
restore goes on, and the warning says so.

The bug class "a phase that changes a unit and that the enter does not know" stays closed because
the list uses `PhaseKind.Changes()`, the rule of the freeze and of the one-change index. A damaged
row or a hold with no known owner is active, so it cannot fall out of the list by a guess.

## Contract

Port `maintenance.Jobs` (its conformance cases are in `pkg/job/jobtest`):

```go
type ActiveJob struct {
	ID         string
	UnitID     string    // stable unit ID from the row column; empty only when the row has none
	Unit       string    // unit reference when the unit exists; empty when it does not
	Phase      string    // empty when the row does not decode
	Damaged    bool      // the store cannot decode the body
	CanceledAt time.Time // the zero time when no cancel is requested
}

type Jobs interface {
	// ActiveJobs lists each job that is dispatched, running or canceling in a phase
	// that changes a unit. It reads the columns of the row, also for a damaged body.
	// A damaged row with an unknown phase or owner counts as changing.
	ActiveJobs(ctx context.Context) ([]ActiveJob, error)
	// CancelJob cancels the job id in the normal way, with one audit entry. It returns
	// nil for a job that ended or that is canceling, and for a job that a previous
	// restore canceled. It cancels a row that does not decode with CancelDamaged and
	// its columns only; it returns nil only when the store confirms the end.
	CancelJob(ctx context.Context, id string, cause JobCancelCause) error
}

type JobCancelCause struct{ RestoreID, RequestedBy string }
```

Port `backup.RestoreOperations`, under the fence of the step:

```go
// StartRestoreJobWait stores the wait and returns the stored one: the first call wins,
// also for the stored start and deadline.
StartRestoreJobWait(ctx context.Context, f durable.StepFence, id RestoreID, bound time.Duration) (JobWait, error)
// SetRestoreJobWaitJobs replaces the list of the jobs that the restore waits for.
SetRestoreJobWaitJobs(ctx context.Context, f durable.StepFence, id RestoreID, jobs []maintenance.ActiveJob) error
// RecordRestoreJobWaitEvent adds one audit object of the wait, with the bounds and the errors of RecordRestoreEvent.
// An object that the row holds already changes nothing.
RecordRestoreJobWaitEvent(ctx context.Context, f durable.StepFence, id RestoreID, object string) error
// RecordRestoreJobEvidence stores the minimal durable record of the jobs and attempts of the
// restore outside the replaced rows. The first row for a job and attempt wins; it returns
// ErrRestoreNotRunning for a restore that ended, durable.ErrClaimLost for a stale fence and
// an error when it cannot store the record.
RecordRestoreJobEvidence(ctx context.Context, f durable.StepFence, id RestoreID, jobs []JobEvidence) error
```

Port `backup.RestoreOperations`, with no fence, for a restore in each state:

```go
// RestoreJobWaitEvents returns the audit objects of the wait in their order. It returns ErrRestoreNotFound
// for an unknown restore.
RestoreJobWaitEvents(ctx context.Context, id RestoreID) ([]string, error)
// RestoreJobEvidence returns the minimal record of the restore, also when the restored data
// has no page for the job. It returns ErrRestoreNotFound for an unknown restore.
RestoreJobEvidence(ctx context.Context, id RestoreID) ([]JobEvidence, error)
// RecordRestoreLateOutcome appends verified late outcome metadata of a pre-swap attempt. It
// does not change the restored job, state or history rows. It returns ErrRestoreNotFound for
// an unknown restore and ErrLateOutcomeDuplicate for a repeated outcome of the same attempt.
RecordRestoreLateOutcome(ctx context.Context, id RestoreID, outcome LateOutcome) error
```

`JobEvidence` holds `JobID`, `Attempt`, `NamespaceID`, `UnitID`, `ActorID`, `Actor`,
`At time.Time`, `LastState`, `ResultStatus` and `RecoveryRef`. `LateOutcome` holds `RestoreID`,
`JobID`, `Attempt`, `NamespaceID`, `UnitID`, `ActorID`, `Actor`, `At time.Time`,
`ResultStatus`, `StateStored` and `Detail`. `Attempt` is the stored name of
`identity.JobAttempt`. It is never written to a warning, an alert, an audit entry or an API
answer.

The fence methods return `durable.ErrClaimLost` for a stale fence and
`ErrRestoreNotRunning` for a restore that ended.

Error of the dispatch: `job.ErrRestoring`, with the restore ID. Wait reason: `restore`. `waitOf` of
`Service.Start` and `afterRefusedDispatch` of the reconcile count it as a wait, like `job.ErrLocked`.

Error of the start of an update and of the lock of a workspace: `maintenance.ErrRestoreWaiting`. Both APIs answer
503 with `Retry-After` and the code `restore.waiting`, as they answer maintenance mode, with the text `a restore waits for the
running work to end, so no new change can start: run the command again after the restore`. The refusal has a denial
entry in the namespace of the unit. The response envelope keeps each field that go-tfe and the Pulumi CLI decode.

New value of the restore error code: `maintenance.active-work`, for a restore that active work stopped.

Stored schema, table `restores`, one column of `workspaces`, two columns of `manual_locks`, and
the two control tables of the evidence, in the baseline of each dialect:

| Column | SQLite | PostgreSQL | Meaning |
| --- | --- | --- | --- |
| `workspaces.lock_restore_id` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | the restore that set the lock, empty for each other lock. A backup holds it, and the stage refuses a value that is no restore ID |
| `manual_locks.restore_id` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | the restore that marked the lock, empty for each other lock. A backup holds it, and the stage refuses a value that is no restore ID |
| `manual_locks.job_id` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | the job that gave no result, empty for each other lock. A backup holds it |
| `job_wait_started_at_ms` | `INTEGER` | `bigint` | UTC milliseconds, NULL with no wait |
| `job_wait_until_ms` | `INTEGER` | `bigint` | UTC milliseconds, NULL with no wait |
| `job_wait_jobs` | `TEXT NOT NULL DEFAULT '[]'` | `text NOT NULL DEFAULT '[]'` | JSON list, at most 100 jobs |
| `job_wait_more` | `INTEGER NOT NULL DEFAULT 0` | `integer NOT NULL DEFAULT 0` | jobs that are not in the list |
| `job_wait_events` | `TEXT NOT NULL DEFAULT '[]'` | `text NOT NULL DEFAULT '[]'` | the audit events of the wait, with the bound of `audit_events` |

Table `restore_job_evidence` (control table, outside the swap):

| Column | SQLite | PostgreSQL | Meaning |
| --- | --- | --- | --- |
| `restore_id` | `TEXT NOT NULL` | `text NOT NULL` | the restore that recorded the row |
| `job_id` | `TEXT NOT NULL` | `text NOT NULL` | the job ID |
| `attempt` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | stored job attempt name, or empty when no attempt is known |
| `namespace_id` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | stable namespace ID |
| `unit_id` | `TEXT NOT NULL` | `text NOT NULL` | stable unit ID |
| `actor_id` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | stable ID of the actor of the recorded action |
| `actor` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | subject of the actor as recorded |
| `at_ms` | `INTEGER NOT NULL` | `bigint NOT NULL` | UTC milliseconds of the last confirmed state |
| `last_state` | `TEXT NOT NULL` | `text NOT NULL` | last confirmed job state |
| `result_status` | `TEXT NOT NULL` | `text NOT NULL` | `unresolved`, `canceled`, `failed`, `unknown`, `left-running` or `verified-late` |
| `recovery_ref` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | reference of an accepted recovery artifact, empty when none; its original authorization boundary stays with the artifact |

Keys and index: `PRIMARY KEY (restore_id, job_id, attempt)`;
`INDEX restore_job_evidence_unit ON restore_job_evidence (unit_id)`.
The table is in the control list, never in the backup list.

Table `restore_job_late_outcomes` (append-only control table, outside the swap):

| Column | SQLite | PostgreSQL | Meaning |
| --- | --- | --- | --- |
| `restore_id` | `TEXT NOT NULL` | `text NOT NULL` | the restore that ended the attempt |
| `job_id` | `TEXT NOT NULL` | `text NOT NULL` | the job ID |
| `attempt` | `TEXT NOT NULL` | `text NOT NULL` | stored job attempt name |
| `namespace_id` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | stable namespace ID |
| `unit_id` | `TEXT NOT NULL` | `text NOT NULL` | stable unit ID |
| `actor_id` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | stable ID of the actor of the verified outcome |
| `actor` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | subject of that actor |
| `verified_at_ms` | `INTEGER NOT NULL` | `bigint NOT NULL` | UTC milliseconds of verification |
| `result_status` | `TEXT NOT NULL` | `text NOT NULL` | the verified result status |
| `state_stored` | `INTEGER NOT NULL CHECK (state_stored IN (0, 1))` | `integer NOT NULL CHECK (state_stored IN (0, 1))` | whether the verified result stored state |
| `detail` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | bounded metadata, never a secret or a state body |

Keys and index: `PRIMARY KEY (restore_id, job_id, attempt, verified_at_ms)`;
`INDEX restore_job_late_outcomes_unit ON restore_job_late_outcomes (unit_id)`.
A row is inserted only and never updated or deleted by a restore.

`POST /api/dustpan/v1/restores` (`server:restore` on `@server`) gets the field `skipJobWait`
(boolean, default false). With `force` false, true answers 400 `request.body-invalid`, starts no
restore, and writes a denial entry.

`GET /api/dustpan/v1/restores/{id}` (`server:restore` on `@server`, no change) gets:

```json
{
  "jobWait": {
    "startedAt": "2026-12-22T03:28:00Z",
    "until": "2026-12-22T03:40:00Z",
    "skipped": false,
    "waiting": true,
    "jobs": [{"id": "job-a", "unitId": "unit-123", "unit": "opentofu:acme/network"}],
    "moreJobs": 0
  }
}
```

`jobWait` is absent before the hold starts, for a restore with no `force` and for a check-only
restore. With no active job, `waiting` is false and `jobs` is empty, and the CLI prints no line.
The times are RFC 3339 in UTC. After the wait, `waiting` is false and `jobs` names the jobs that
were left. `unitId` is the stable unit ID. `unit` is present also for a damaged row when the
unit exists. It is absent only when the unit does not exist.

Warnings of a restore, each with a stable code: `jobs-left-running` (with the jobs in `jobWait`),
`jobs-not-canceled` (with the jobs), `job-locks-kept` (the workspaces that hold a lock after the
swap, or before it when the restore ended there), `job-locks-lost` (the stacks and workspaces
with no lock after the swap, each with its job), `jobs-unreadable` (with the stable unit IDs and
the sentence on the backup), `job-list-failed`, and `job-page-missing` (the restored data has no
page for a job, with its minimal durable record; names the job and the stable unit ID).

CLI output, one line on standard error at the first read and at each change of the list:

```text
waiting for 2 jobs until 2026-12-22T03:40:00Z: job-a (opentofu:acme/network), job-b (pulumi:acme/app/prod)
```

When the unit label is missing, the job shows `(unit <stable unit ID>)` in its place.

## Audit

| Event | Scope | Text names |
| --- | --- | --- |
| Cancel of a job | the namespace of the job | the job, the restore, the person who asked |
| Start of the wait and of the hold | `@server` | the restore, the end of the wait, the count of jobs |
| Go on with jobs left | `@server` | each job, stable unit ID and unit, at most 100, and a count of the rest |
| Refused start of an update or a run | the namespace of the unit | the stable unit ID, the restore, the outcome `denied` |
| Skip of the wait | `@server` | the person, and each job as above |
| Lock set by the swap, or not possible | the namespace of the unit, or `@server` when the unit is missing | the stable unit ID, the restore, the job, and that a person must examine the infrastructure |
| Minimal record for a missing job page | `@server` | the restore, each job and stable unit ID, and that the record stays outside the replaced rows |
| Pre-swap signed write after the swap | `@server` | the job, the restore, and the outcome `denied` |
| Verified late outcome metadata | `@server` | the job, the restore, the time, the result status and whether the state was stored |

The swap replaces the audit log. So the restore keeps its own `@server` events in
`job_wait_events` and in `restore_job_evidence`, and writes them again after the swap, as it does
today for the canceled units. The names of the canceled jobs are in them. Two places read both
lists, first the events of the wait and then the events of the restore: `afterApplyEntries`, the
step after the apply, and `appendEvents`, for a restore that ended before its swap, also through
the sweep. `touchedLive` reads only the events of the restore. A dispatch that waits for a
restore writes no entry, as a dispatch that waits for a busy unit: the job shows the reason, and
the entry of the wait records the hold.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Boundary | `skipJobWait` needs `force`, in the handler and again in `RestoreService.Start` | send it alone to each one |
| Boundary | a warning, an alert and an audit entry stay when the unit is missing | remove the unit from the restored data and read all three |
| Store | the wait is written under the fence of the step | write it with a stale fence |
| Store | the write of the hold waits for each write in flight | a dispatch that read no hold and did not commit yet |
| Store | the hold is read in the transaction of the dispatch, of the start of an update and of the lock of a workspace | each one from a second instance during the wait |
| Store | the swap sets the lock of a job again in its transaction, and carries marked holds for both engines | remove the write and run a `tofu apply` or a `pulumi up` after the restore |
| Store | the holder of a marked lock is a reserved subject | create the subject through each API and a sign-in; use the TFE API with the token of the old job |
| Domain | a marked lock refuses the normal unlock and each state write | the same calls with the subject of the holder, as if the first layer failed |
| Domain and store | a marked manual lock never passes a phase that started before it, in the service and in the transaction of the start | start an update with the token of the old job, once with the check of the service removed |
| Domain | the removal by the holder and the force-unlock with `unit:manage` only are refused for a marked manual lock | each one, on a lock of a person that got the mark |
| Store | the store refuses the delete of a marked manual lock that the service did not check | call `RemoveLock` and `ForceRemoveLock` of the store directly |
| Store | the new lock has a new ID (HTTP backend only) | write state and unlock with the old lock ID after the restore |
| Use | a stored end that is later than the longest bound counts as ended | store the year 9999 and see the restore go on |
| Use | a pre-swap signed write after the swap is refused before forced continuation is enabled | send the old attempt result and state write after the swap on each store |
| Use | an unavailable store aborts before the swap and an abandoned wait does not advance the fence | fail each store read and write during the wait, and read the failover version |
| Use | a damaged row and missing ownership are a conservative hold | damage a changing row and a plan row; remove the job row of a lock |
| Use | the minimal record is stored before the swap, and a missing page needs it | fail the evidence write and see the restore abort before the swap |
| Use | a verified late outcome changes no restored history and a recovery artifact keeps its authorization boundary | send a signed late result and read the restored job, state and artifact access |
| Limit | at most 100 jobs in the row and in an entry | 101 jobs |
| Fail closed, without `force` | an unreadable row or a list that fails refuses the restore | damage a row |
| Later layers | the fence, the takeover rule and the refusals of late writes protect a job that is left | in the prerequisite task of decision 19 |

"Fail closed" has one exception, with `force`: an unreadable row does not stop the restore. The
operator asked for it, the row is named in a warning and in an entry, and the row stays a
conservative hold until a person releases the infrastructure; it never becomes success.

## Risks

- A job that a runner claims just before the hold gets less than its full grace. The stale-write
  fence covers it before forced continuation is enabled.
- A forced restore can take the whole wait when a runner is lost. The API and the CLI show why,
  and `--skip-job-wait` is the way out.
- A canceled restore does not start the canceled jobs again. The guide says so.
- During the wait, no team can start a change, and `tofu plan` is refused. The wait has an end,
  and the answer names the restore.
- The hold stays while no worker runs. The state of the restore shows it, and a worker ends it.
- A missing job page has no page to show its result. The minimal record and the audit entry keep
  the facts, and the restored history is not changed by a late outcome.
- An accepted recovery artifact can outlive the restore. It stays under its original
  authorization boundary and is never installed by the restore.
- Forced continuation stays off until stale-write fencing is in place and tested on both stores.

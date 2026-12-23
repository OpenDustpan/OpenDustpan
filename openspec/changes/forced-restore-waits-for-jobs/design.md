## Context

A forced restore has two duties that pull apart: give each running tool the time to save its
state, and always reach the restore. A bound for each job does not end, because each new apply
starts a new wait. So the bound belongs to the restore.

## Decisions

1. **One deadline for each restore.** The step `enter-maintenance` of a forced restore stores the start and
   the end of the wait on the row of the restore, under the fence of the step, before its first list of the jobs. It
   does this also when no job is active. A check-only restore stores no wait. A second write keeps the first
   deadline. The end is the start plus the longest grace in use plus `runner.ReportTime`, on the clock of the database.
2. **The longest grace in use.** On main, this is the constant `runner.GraceChanges`, so the wait
   is `runner.SessionCancelBound`. When the grace becomes a setting of the pool, the change that
   adds it uses the longest grace that the active jobs stored at their start. No text of the
   product names a number of minutes. ADR 459 gives the numbers of today for its reader.
3. **The loop.** The step lists the active jobs, cancels each one that is not canceling yet,
   stores the list on the row, and lists again after 5 seconds. It ends when no job that can
   save its state is left, or at the deadline. The runner of the restore renews its claim during the wait. A
   cancel of the restore ends the wait.
4. **Errors in the loop.** A list or a cancel that fails while the database answers is not an error of
   the step, so it uses none of the 5 attempts of the operation (`durable.DefaultMaxAttempts`).
   Examples are a version conflict, a failed read of the fence and a failed audit entry. The loop
   tries again at the next round. At the deadline, the job that it could not cancel is in the warning
   `jobs-not-canceled`. An error of a database that does not answer is an error of the step, as today.
   After 5 of them the restore ends `failed`, and no live data changed.
5. **A damaged row.** The list reads the columns `state`, `current_changes` and `unit_id`, and not the
   body. So a damaged row in a plan phase stops nothing, and the answer names the unit of the row. With
   `force`, the step tries one time to cancel it (`job.Store.CancelDamaged`) and never waits for it. A row that
   stays is in the warning `jobs-unreadable`. The warning also says that the backup taken before the
   restore holds the row, and that a restore refuses such a backup. A job whose cancel is older
   than the bound does not cause a wait either, so a second forced restore waits only for the rest of the time.
6. **The enter after the wait.** The enter lists the jobs before its first cancel of an update and before its
   first release of a workspace lock. Before the deadline, a job that is still in its grace stops the enter
   there, and the loop goes on. So no update and no lock of a job is taken away in its grace. At the deadline,
   the enter goes on. It cancels the updates and the runs of the users as on main. It does not release the
   lock of a job whose phase changes the unit (`jobs.current_changes`) or whose row does
   not exist, for example after an earlier restore, also after the deadline: only a person releases the lock of an operation that
   gave no result (ADR 439 decisions 1 and 16.3). The column `workspaces.lock_job_id` tells which lock it is.
   The same is true for a Pulumi update that belongs to a job (`updates.job_id`): the enter does not cancel it,
   because that cancel is a release that needs a person (ADR 439 decision 17). The update keeps its stack locked, and its
   lease ends with the claim of the job, or with the higher failover version of the restore. A warning names each lock and
   each update that the enter left. A marked lock (decision 15) also stays. Decision 15 gives what the swap does with them. The lock of a job in a plan phase is released as on main.
7. **A stop in the wait changes nothing live.** On main, `touchedLive` (`pkg/backup/restore_service.go`) reports
   a restore that stored an audit event, and `fenceEnded` then raises the failover version of every
   namespace. Each lease, lock and token is stale after that, and a tool in its grace cannot save its state. So the
   events of the wait are in their own column, `job_wait_events`, which `touchedLive` does not
   read. A restore that recorded no enter, stored no event of a canceled update or run and has no
   maintenance flag raises no version. This is the same for a cancel, a failure and an end with no finish write.
   A restore that got further raises the version as today.
8. **The hold.** The stored wait of a restore in the state `checking` or `applying` is the hold. It covers the
   whole installation. There is no second row to remove.
   - A phase: `checkDispatch` reads it in the query of the manual lock, which each dispatch already makes. It
     refuses each phase that changes a unit, and each phase of an OpenTofu job, also a plan. `tofu plan` takes the lock of
     its workspace, and the lock request does not say what follows. So a plan that dispatched would fail with 503, and a
     drift schedule pauses after 5 failed checks (ADR 263 decision 16). The plan stays `queued` with the wait reason `restore`.
   - An update that changes a stack, and the lock of a workspace: the write transaction already reads the
     installation state in one statement before each write. These two starts read the hold in the same
     statement. No start makes a new round trip.
   - The plan of a Pulumi job and `pulumi preview` start. `tofu plan` of a person is refused. A save, a renewal and an end of an
     update that runs do not read the hold. A state write and an unlock by the holder of a lock do not read it either.
9. **The end of the hold.** The hold ends when the row of the restore ends.

   | How the restore ends | When the hold ends |
   | --- | --- |
   | It succeeds or fails, with its finish write | at once |
   | Its instance dies | another worker takes it over after the lease of 30 seconds, and the hold goes on until that worker ends it |
   | A cancel, or a stop with no finish write | when the sweep of a worker marks the row `failed`. The sweep runs every 30 seconds |
   | No worker runs | not before a worker runs again |

   The guide gives these times.
10. **No start slips past the hold.** On PostgreSQL, the write of the hold takes the exclusive form of the write lock, as the
    enter does (`lockWritesExclusive`). SQLite has one writer. So a start that read no hold commits before the
    hold does, and the first list finds its job. Each later start reads the hold. The enter then meets no new
    work, so updates cannot use up its 3 attempts, and it never cancels an update and then goes back to a wait.
    The write waits at most 10 seconds for the writes in flight. After that, it is an error of the step, as for the enter.
    One limit stays: an OpenTofu plan that dispatched before the hold and asks for its lock after it fails with 503. This is
    one failed check of its schedule.
11. **Maintenance mode that is already on.** A cancel cannot reach a runner then, so the step does
    not wait. It names the jobs that are active.
12. **The skip.** `skipJobWait` cancels the jobs one time and sets the deadline to the start. There
    is one code path, with a wait of zero. A restore that already waits does not take the flag: the
    operator cancels it, waits for the state `failed`, and starts another one. The jobs stay canceled.
13. **`POST /api/dustpan/v1/maintenance/enter`.** It needs `server:maintenance`, and it never cancels a job. With a job in a
    phase that changes a unit, it answers 409 and names the jobs, also with `force`. It lists the jobs before its first
    cancel, so this refusal cancels no update and releases no lock. It has no hold. One race stays: a
    job can dispatch between that list and the write of the mode. The check after the write then finds it, the server goes back
    to normal mode, and the 409 names the jobs and also the updates and runs that the enter canceled. An
    installation with a damaged row in a changing phase enters maintenance mode only after a cancel of that
    job, or with a forced restore.
    Alternative that we looked at: write the mode first, list the jobs, and only then cancel. It does not work,
    because a cancel of an update and a release of a lock are writes that the store refuses in maintenance mode. A
    write path that is exempt from that check, or a move back to normal mode before the cancel, would weaken the mode or
    open the race again. Main has the same race for updates and locks.
14. **The change of the audit chain.** `pkg/dustpan/auditchain.go` enters maintenance mode with no `force` at the start
    of a change and at its approval. A job in a changing phase now refuses both. At the start, the server writes the warning of
    main, and the approval enters again. At the approval, the answer is the refusal of active work, and it names the jobs. The person
    approves again after the jobs ended.
15. **The lock after the swap.** On main, the swap releases every workspace lock (`fenceRestored` on PostgreSQL,
    `releaseStagedWorkspaceLocks` on SQLite), and the updates come from the backup. The swap now sets a new lock, with a mark on the
    lock itself: the column `workspaces.lock_restore_id` holds the restore that set it, and is empty for each other lock.
    - **Which locks.** The swap reads the old live data and the restored data, each before the release. From both, it takes each workspace
      with a marked lock, and each lock with a `lock_job_id` whose job row says `current_changes`, or whose job row does not exist. A
      marked lock is taken with no look at the job row: a backup can hold the same job in its plan phase. The lock that is only in the backup counts too, for
      example on a new server, and also when the old live data knows the end of that job: the restored state does not hold its result.
    - **Where the read happens.** On PostgreSQL in `finishSwap`, before it drops the schema `previous` (`names.drop`). It passes the
      list to `fenceRestored`, which writes the locks after its release. On SQLite in `releaseStagedWorkspaceLocks`, from
      `live` and `main`. Both are in the transaction of the swap.
    - **The new lock.** The swap finds the restored workspace by its stable ID, and writes `lock_id` (new), `lock_holder`,
      `lock_reason`, `lock_job_id`, `lock_restore_id`, `locked_at_ms` and the lock of the inventory entry. `lock_token_id` is empty.
      The reason is `a job of before the restore gave no result: restore <restore ID>, job <job ID>`. A lock that had a mark keeps its first restore ID and job.
    - **The holder** is the subject `housekeeping:restore`. No API and no sign-in can make a subject with this prefix
      (`refuseHousekeepingSubject`), and no credential resolves to it. The subject `maintenance`, which the enter uses on main, is not
      reserved: an administrator can create it, so it cannot be the holder. The holder has no grant.
    - **Two layers.** The TFE protocol sends no lock ID, and `Lock.TakenBy` is true for the old job, because the job ID is on the new lock. So
      the new lock ID protects only the HTTP backend. The first layer is the holder. The second layer is the mark: `TakenBy` is false for a marked lock,
      and the unlock, the state write, the declare and the finalize refuse a marked lock also when the subject is the holder.
    - **The release.** Only a force-unlock with `unit:write-forced`. No lease, no end of a job and no housekeeping ends it. A client-encrypted state has no fence, so its
      force-unlock also needs the forced-write switches of the namespace and of the workspace, as on main (ADR 44 decision 4).
    - **A later enter or restore.** No tool runs under a marked lock, so it is no active work: it stops no enter, also without `force`, and no enter
      releases it.
    - **A workspace with no lock.** When the restored data does not hold the ID, the warning `job-locks-lost` names the workspace and the job, and says
      when another workspace with this name exists in the restored data.
    - **A Pulumi stack.** A running update that the backup holds stays `running` and holds its stack, as on main. When the backup is older than the update,
      nothing holds the stack. In both cases the swap sets a manual lock with a mark on the restored stack (ADR 459 question 1, option B, asks the owner).
      The swap makes no update, because history would then show an operation that never ran.
      - **The mark.** `manual_locks` gets the columns `restore_id` and `job_id`, empty for each other lock. The holder and the reason are those of the workspace lock. The time is the time of the swap.
      - **What it stops.** Each start of an update that changes the stack, with its import and the restore of an old version, in the service and in the transaction of the start
        (`refuseManualLock`, `refuseStartUnderManualLock`), and also the delete, the rename and each new phase. A save under a lease is not stopped on main. After the swap
        the lease of an update in the backup is expired, so nobody can save under it. A preview and an edit of the tags pass.
      - **The old job.** On main, `LockForPhase` passes a job whose phase started before the lock. The backup can hold the old job as running, so it would pass. A marked lock
        never passes, whatever the clock answers.
      - **The release.** `ForceUnlock` needs `unit:manage` on main. For a marked lock it also needs `unit:write-forced`. The store refuses the removal of a marked lock unless the service
        says that it checked this, in the transaction that reads the lock, so a mark that comes between the check and the delete is not lost. `RemoveLock` refuses a marked lock also for its holder.
      - **One lock for each object.** The key is the kind and the ID, so a lock on the collection or on the namespace does not prevent the lock on the stack. When the stack has a manual lock
        in the restored data, that lock keeps its holder, reason and time, and gets the mark. The warning names the job. A lock that had a mark keeps its first restore and job.
      - **An import.** The mark also outlives the end of an import (ADR 241), whose lock is not in the store yet: the end of the import must not remove a marked lock.
      - **A stack that the backup does not hold** gets no lock, and `job-locks-lost` names it, as for a workspace.
    - This applies to each restore that swaps, also with no `force`.
    - The swap returns the lists. The step stores them in its result, and the warnings, the alerts and the audit entries read them there.
16. **The lock of a job through the HTTP backend.** On main, `LockWithIDForJob` gets the job and stores none (`lockAs` writes `JobID: ""`), so only a
    lock of the TFE API has a `lock_job_id`. Without it, the enter takes the lock of a job for the lock of a person. The first task stores the job there too, as its own bug fix.
    The effect: a state write by another job or token of the same subject is refused (`refuseOtherBinding`, `lockTakenByOtherToken`). The job itself passes,
    because each write and each unlock of the HTTP backend carries the job (`workspace.WithJob`). The unlock by lock ID does not change.
17. **What the person sees.** A 423 of the HTTP backend holds the reason in `Info`. The 409 of the TFE API names only the holder on main. For a marked lock, `lockConflictDetail` adds the reason
    after the phrase `is locked by User <holder>`, which go-tfe reads. The CLI may not print this detail, so the e2e step records the text, and the guide tells where the reason is.
    The API of a workspace shows the restore ID of the mark, so a page can show a banner until the force-unlock. The restore sends one alert of high severity for each marked lock and each unit of
    `job-locks-lost` (ADR 439 decision 15). A late result for a job that the restore ended, or that the restored data does not hold, is refused. The audit entry keeps the job, the exit code, the time, and whether the state was stored.
18. **Denied unlocks.** On main, `unlockWorkspace` of the TFE API writes a denial entry only for `ErrLockTokenMismatch`. It writes one for each `ErrLockedByOther` now, so a try to unlock a marked lock is in the audit log.

## Structure

The deadline and the hold are one stored value, so one cannot exist without the other.
`JobWait` has unexported fields, and `NewJobWait` is the only constructor. It refuses an end before
the start and an end later than the longest bound. An unusable stored value is a wait that ended: the
restore goes on, and the warning says so.

The bug class "a phase that changes a unit and that the enter does not know" stays closed because
the list uses `PhaseKind.Changes()`, the rule of the freeze and of the one-change index.

## Contract

Port `maintenance.Jobs` (its conformance cases are in `pkg/job/jobtest`):

```go
type ActiveJob struct {
	ID         string
	Unit       string    // empty when the unit of the row does not exist
	Damaged    bool      // the store cannot decode the body
	CanceledAt time.Time // the zero time when no cancel is requested
}

type Jobs interface {
	// ActiveJobs lists each job that is dispatched, running or canceling in a phase
	// that changes a unit. It reads the columns of the row, also for a damaged body.
	ActiveJobs(ctx context.Context) ([]ActiveJob, error)
	// CancelJob cancels the job id in the normal way, with one audit entry. It returns
	// nil for a job that ended or that is canceling. It cancels a row that does not decode
	// with its columns only.
	CancelJob(ctx context.Context, id string, cause JobCancelCause) error
}

type JobCancelCause struct{ RestoreID, RequestedBy string }
```

Port `backup.RestoreOperations`, under the fence of the step:

```go
// StartRestoreJobWait stores the wait and returns the stored one: the first call wins.
StartRestoreJobWait(ctx context.Context, f durable.StepFence, id RestoreID, bound time.Duration) (JobWait, error)
// SetRestoreJobWaitJobs replaces the list of the jobs that the restore waits for.
SetRestoreJobWaitJobs(ctx context.Context, f durable.StepFence, id RestoreID, jobs []maintenance.ActiveJob) error
// RecordRestoreJobWaitEvent adds one audit object of the wait, with the bounds and the errors of RecordRestoreEvent.
// An object that the row holds already changes nothing.
RecordRestoreJobWaitEvent(ctx context.Context, f durable.StepFence, id RestoreID, object string) error
```

Port `backup.RestoreOperations`, with no fence, for a restore in each state:

```go
// RestoreJobWaitEvents returns the audit objects of the wait in their order. It returns ErrRestoreNotFound
// for an unknown restore.
RestoreJobWaitEvents(ctx context.Context, id RestoreID) ([]string, error)
```

The first three return `durable.ErrClaimLost` for a stale fence and `ErrRestoreNotRunning` for a restore that ended.

Error of the dispatch: `job.ErrRestoring`, with the restore ID. Wait reason: `restore`. `waitOf` of
`Service.Start` and `afterRefusedDispatch` of the reconcile count it as a wait, like `job.ErrLocked`.

Error of the start of an update and of the lock of a workspace: `maintenance.ErrRestoreWaiting`. Both APIs answer
503 with `Retry-After` and the code `restore.waiting`, as they answer maintenance mode, with the text `a restore waits for the
running work to end, so no new change can start: run the command again after the restore`. The refusal has a denial
entry in the namespace of the unit.

New value of the restore error code: `maintenance.active-work`, for a restore that active work stopped.

Stored schema, table `restores`, one column of `workspaces` and two columns of `manual_locks`, in the baseline of each dialect:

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

`POST /api/dustpan/v1/restores` (`server:restore` on `@server`) gets the field `skipJobWait` (boolean,
default false). With `force` false, true answers 400 `request.body-invalid`.

`GET /api/dustpan/v1/restores/{id}` (`server:restore` on `@server`, no change) gets:

```json
{
  "jobWait": {
    "startedAt": "2026-12-22T03:28:00Z",
    "until": "2026-12-22T03:40:00Z",
    "skipped": false,
    "waiting": true,
    "jobs": [{"id": "job-a", "unit": "opentofu:acme/network"}],
    "moreJobs": 0
  }
}
```

`jobWait` is absent before the hold starts, for a restore with no `force` and for a check-only restore. With no active job,
`waiting` is false and `jobs` is empty, and the CLI prints no line. The times are RFC 3339 in UTC. After
the wait, `waiting` is false and `jobs` names the jobs that were left. `unit` is present also for an unreadable row. It is
absent only when the unit does not exist.

Warnings of a restore, each with a stable code: `jobs-left-running` (with the jobs in `jobWait`),
`jobs-not-canceled` (with the jobs), `job-locks-kept` (the workspaces that hold a lock after the swap, or before it when the
restore ended there), `job-locks-lost` (the stacks and workspaces with no lock after the swap, each with its job), `jobs-unreadable` (with the units and the sentence on the backup), `job-list-failed`.

CLI output, one line on standard error at the first read and at each change of the list:

```text
waiting for 2 jobs until 2026-12-22T03:40:00Z: job-a (opentofu:acme/network), job-b (pulumi:acme/app/prod)
```

## Audit

| Event | Scope | Text names |
| --- | --- | --- |
| Cancel of a job | the namespace of the job | the job, the restore, the person who asked |
| Start of the wait and of the hold | `@server` | the restore, the end of the wait, the count of jobs |
| Go on with jobs left | `@server` | each job and its unit, at most 100, and a count of the rest |
| Refused start of an update or a run | the namespace of the unit | the unit, the restore, the outcome `denied` |
| Skip of the wait | `@server` | the person, and each job as above |
| Lock set by the swap, or not possible | the namespace of the unit | the unit, the restore, the job, and that a person must examine the infrastructure |

The swap replaces the audit log. So the restore keeps its own `@server` events in `job_wait_events` and writes them
again after the swap, as it does today for the canceled units. The names of the canceled jobs are in them. Two places
read both lists, first the events of the wait and then the events of the restore: `afterApplyEntries`, the step after the
apply, and `appendEvents`, for a restore that ended before its swap, also through the sweep. `touchedLive` reads only the
events of the restore.
A dispatch that waits for a restore writes no entry, as a dispatch that waits for a busy unit: the job shows
the reason, and the entry of the wait records the hold.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Boundary | `skipJobWait` needs `force`, in the handler and again in `RestoreService.Start` | send it alone to each one |
| Store | the wait is written under the fence of the step | write it with a stale fence |
| Store | the write of the hold waits for each write in flight | a dispatch that read no hold and did not commit yet |
| Store | the hold is read in the transaction of the dispatch, of the start of an update and of the lock of a workspace | each one from a second instance during the wait |
| Store | the swap sets the lock of a job again in its transaction | remove the write and run a `tofu apply` after the restore |
| Store | the holder of a marked lock is a reserved subject | create the subject through each API and a sign-in; use the TFE API with the token of the old job |
| Domain | a marked lock refuses the normal unlock and each state write | the same calls with the subject of the holder, as if the first layer failed |
| Domain and store | a marked manual lock never passes a phase that started before it, in the service and in the transaction of the start | start an update with the token of the old job, once with the check of the service removed |
| Domain | the removal by the holder and the force-unlock with `unit:manage` only are refused for a marked manual lock | each one, on a lock of a person that got the mark |
| Store | the store refuses the delete of a marked manual lock that the service did not check | call `RemoveLock` and `ForceRemoveLock` of the store directly |
| Store | the new lock has a new ID (HTTP backend only) | write state and unlock with the old lock ID after the restore |
| Use | a stored end that is later than the longest bound counts as ended | store the year 9999 and see the restore go on |
| Limit | at most 100 jobs in the row and in an entry | 101 jobs |
| Fail closed, without `force` | an unreadable row or a list that fails refuses the restore | damage a row |
| Later layers | the fence, the takeover rule and the refusals of late writes protect a job that is left | in the fix of the issue |

"Fail closed" has one exception, with `force`: an unreadable row does not stop the restore. The operator asked
for it, and the row is named in a warning and in an entry.

## Risks

- A job that a runner claims just before the hold gets less than its full grace. The later layers cover it.
- A forced restore can take the whole wait when a runner is lost. The API and the CLI show why, and
  `--skip-job-wait` is the way out.
- A canceled restore does not start the canceled jobs again. The guide says so.
- During the wait, no team can start a change, and `tofu plan` is refused. The wait has an end, and the answer names the restore.
- The hold stays while no worker runs. The state of the restore shows it, and a worker ends it.

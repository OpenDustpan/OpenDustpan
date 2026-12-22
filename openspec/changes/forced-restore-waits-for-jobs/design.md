## Context

A forced restore has two duties that pull apart: give each running tool the time to save its
state, and always reach the restore. A bound for each job does not end, because each new apply
starts a new wait. So the bound belongs to the restore.

## Decisions

1. **One deadline for each restore.** The step `enter-maintenance` stores the start and the end
   of the wait on the row of the restore, under the fence of the step, before the first cancel.
   A second write keeps the first deadline. The end is the start plus the longest grace in use
   plus `runner.ReportTime`, on the clock of the database.
2. **The longest grace in use.** On main, this is the constant `runner.GraceChanges`, so the wait
   is `runner.SessionCancelBound`. When the grace becomes a setting of the pool, the change that
   adds it uses the longest grace that the active jobs stored at their start. No text of this
   change names a number of minutes.
3. **The loop.** The step lists the active jobs, cancels each one that is not canceling yet,
   stores the list on the row, and lists again after 5 seconds. It ends when no readable job is
   left, or at the deadline. The runner of the restore renews its claim during the wait. A
   cancel of the restore ends the wait.
4. **What never causes a wait.** A row that the server cannot read, and a list that fails for
   another reason than a database that does not answer. A job whose cancel is older than the bound
   does not cause a wait either, so a second forced restore waits only for the rest of the time. Both give a warning. The step does not
   cancel an unreadable row, because no unit and no phase of it are known.
5. **The enter after the wait.** The enter gets the time of the deadline. Before the deadline, a
   job that the last check finds puts the server back in normal mode, and the loop goes on. After
   the deadline, the enter goes on with the jobs that are left. The check after the enter exists
   on main for updates and runs, and jobs join it.
6. **The hold.** The stored wait of a restore in the state `checking` or `applying` is the hold.
   `checkDispatch` reads it in the query of the freeze, so a dispatch makes no new round trip.
   The hold covers the whole installation and ends with the restore. There is no second row to
   remove, so a restore that fails cannot leave a hold behind.
7. **No lock between the dispatch and the hold.** A dispatch that read no hold can commit after
   the first list. The next list finds it, and the check after the enter finds the last one,
   because the enter waits for the writes in progress.
8. **Maintenance mode that is already on.** A cancel cannot reach a runner then, so the step does
   not wait. It names the jobs that are active.
9. **The skip.** `skipJobWait` cancels the jobs one time and sets the deadline to the start. There
   is one code path, with a wait of zero. A restore that already waits does not take the flag: the
   operator cancels it and starts another one. The jobs stay canceled.
10. **`POST /api/dustpan/v1/maintenance/enter` with `force`.** A request cannot wait that long. It
    cancels each job, and answers 409 with the jobs. It passes a job whose cancel is older than the
    bound, and a row that the server cannot read.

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
	Unit       string    // empty for a row that the store cannot decode
	CanceledAt time.Time // the zero time when no cancel is requested
}

type Jobs interface {
	ActiveJobs(ctx context.Context) ([]ActiveJob, error)
	// CancelJob cancels the job id in the normal way, with one audit entry. It returns
	// nil for a job that ended or that is canceling, and ErrJobUnreadable for a row
	// that the store cannot decode.
	CancelJob(ctx context.Context, id string, cause JobCancelCause) error
}

type JobCancelCause struct{ RestoreID, RequestedBy string } // RestoreID is empty for an enter
```

Port `backup.RestoreOperations`, under the fence of the step:

```go
// StartRestoreJobWait stores the wait and returns the stored one: the first call wins.
StartRestoreJobWait(ctx context.Context, f durable.StepFence, id RestoreID, bound time.Duration) (JobWait, error)
// SetRestoreJobWaitJobs replaces the list of the jobs that the restore waits for.
SetRestoreJobWaitJobs(ctx context.Context, f durable.StepFence, id RestoreID, jobs []maintenance.ActiveJob) error
```

Both return `durable.ErrClaimLost` for a stale fence and `ErrRestoreNotRunning` for a restore that ended.

Error of the dispatch: `job.ErrRestoring`, with the restore ID. Wait reason: `restore`. `waitOf` of
`Service.Start` and `afterRefusedDispatch` of the reconcile count it as a wait, like `job.ErrLocked`.

New value of the restore error code: `maintenance.active-work`, for a restore that active work stopped.

Stored schema, table `restores`, in the baseline of each dialect:

| Column | SQLite | PostgreSQL | Meaning |
| --- | --- | --- | --- |
| `job_wait_started_at_ms` | `INTEGER` | `bigint` | UTC milliseconds, NULL with no wait |
| `job_wait_until_ms` | `INTEGER` | `bigint` | UTC milliseconds, NULL with no wait |
| `job_wait_jobs` | `TEXT NOT NULL DEFAULT '[]'` | `text NOT NULL DEFAULT '[]'` | JSON list, at most 100 jobs |
| `job_wait_more` | `INTEGER NOT NULL DEFAULT 0` | `integer NOT NULL DEFAULT 0` | jobs that are not in the list |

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

`jobWait` is absent when the restore did not force or found no job. The times are RFC 3339 in UTC. After
the wait, `waiting` is false and `jobs` names the jobs that were left. `unit` is absent for an unreadable row.

Warnings of a restore, each with a stable code: `jobs-left-running` (with the jobs in `jobWait`),
`jobs-unreadable` (with the count), `job-list-failed`.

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
| Skip of the wait | `@server` | the person, and each job as above |

The swap replaces the audit log. So the restore keeps its own `@server` events on its row and writes them
again after the swap, as it does today for the canceled units. The names of the canceled jobs are in them.
A dispatch that waits for a restore writes no entry, as a dispatch that waits for a busy unit: the job shows
the reason, and the entry of the wait records the hold.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Boundary | `skipJobWait` needs `force`, in the handler and again in `RestoreService.Start` | send it alone to each one |
| Store | the wait is written under the fence of the step | write it with a stale fence |
| Store | the hold is read in the transaction of the dispatch | dispatch from a second instance during the wait |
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

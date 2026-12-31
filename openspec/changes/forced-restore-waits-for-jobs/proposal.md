Issue: #5715 (part of it).

## Why

**Persona: operator.** The operator restores a backup while runners work. On main, a
restore enters maintenance mode with no look at what the jobs will do after the swap,
and no wait for a job that changes resources to save its state. A runner that applies a
change then gets 503 for each renewal, loses its claim, and the launcher kills the tool.
The last state of the tool can be lost, and no answer names the job.

The user path after this change:

1. **CLI.** `opendustpan restore --server <url> --backup <id>` stops at active changing
   work, and names each job and its unit. No data changed. A damaged job row or a hold
   with no known owner is a conservative hold, not a guess.
2. **CLI.** The operator waits for the job, or runs the command again with `--force`. The
   forced restore closes admission durably before it lists the jobs, requests cancellation
   of each job one time in the normal way, and lets the tool save its final state in its
   grace. It uses one persisted deadline on the restore row: the stored start of the wait
   plus the longest applicable grace plus the report time. A takeover keeps the deadline
   and cannot restart the clock.
3. **CLI.** While the server waits, the command prints the jobs and the end of the wait:
   `waiting for 2 jobs until 2026-12-22T03:40:00Z: job-a (opentofu:acme/network), job-b (pulumi:acme/app/prod)`.
4. **API.** `GET /api/dustpan/v1/restores/{id}` shows the same facts in `jobWait` once the
   wait is stored. `jobWait` is absent before the hold starts, for a restore with no
   `force`, and for a check-only restore.
5. The restore goes on when the jobs ended, or at the deadline. A job that is left, a
   cancel that failed, a damaged row, a lost runner and a hold with no known owner are in
   warnings and in the audit log, and none of them becomes success. The swap carries
   unresolved holds through the restore for both engines: a marked workspace lock and a
   marked manual lock on a Pulumi stack. A missing job page is acceptable only when its
   minimal durable record survives outside the replaced rows. A pre-swap signed write is
   refused after the swap, and verified late outcome metadata changes no restored history.
   A person who starts an update or a run during the wait gets an answer that names the
   restore as the reason. An unavailable store aborts the restore before the swap, and an
   abandoned wait does not advance the fence.
6. **CLI.** An operator who cannot wait adds `--skip-job-wait` with `--force`. Its help
   says that running tools are killed and that their last state can be lost. The server
   writes an audit entry that names the person and the jobs.
7. **Docs page.** `docs/guides/backup-restore-upgrade.md` walks this path, and tells the
   operator to compare the real resources with the restored state after it, to examine
   each marked lock, to read the minimal record when a job page is missing, to keep a
   recovery artifact under its original authorization boundary, and that forced
   continuation waits for stale-write fencing.

| Error the person may hit | Answer | What helps |
| --- | --- | --- |
| Active changing work, no `--force` | the restore ends `failed`, code `maintenance.active-work`, with each job | `opendustpan restore ... --force` |
| `--skip-job-wait` with no `--force` | 400 `request.body-invalid`, and a usage error of the CLI that names the flag | the same command with `--force` |
| A new `pulumi up`, `tofu apply` or `tofu plan` during the wait. `pulumi preview` works | 503 `restore.waiting`: `a restore waits for the running work to end, so no new change can start: run the command again after the restore` | the same command after the restore |
| The operator does not want to wait more | the state stays `checking` or `applying` with `jobWait` | `POST /restores/{id}/cancel`, a wait for the state `failed`, then a start with `--force --skip-job-wait` |
| The database does not answer during the wait | the restore ends `failed` before the swap, and no live data or failover version changed | the same command after the database answers |
| A job page is missing after the restore | the minimal durable record outside the replaced rows holds the job, attempt, stable unit ID, actor, time, last confirmed state and result status | read the record and the audit entry, and examine the unit before the next change |
| A pre-swap signed write arrives after the swap | the server refuses it, and records verified late outcome metadata without a change to the restored history | read the metadata and the audit entry; do not install it |

## Evidence (main at 97123f36a)

- `rg -n "type Jobs interface" pkg/maintenance/jobs.go` answers `42:type Jobs interface`.
  The interface lists `ActiveJobs` only: `rg -n "CancelJob" pkg/maintenance pkg/job/service*.go`
  answers nothing (exit 1). Main refuses active changing work without `force`, and with
  `force` it goes on and names the jobs, but it cancels no job and stores no wait.
- `pkg/backup/restore_steps.go:1346`, `stepEnter`: the step calls `enterOrRecheck` with
  `Force` and has no wait, stored deadline, durable admission closure or hold.
- `pkg/runner/coordinator.go:211`: `const SessionCancelBound = GraceChanges + ReportTime`.
  A renewal later than this after the cancel is refused, so the wait has a natural end.
- `pkg/backup/pre_backup_owner.go:43`: `CodeActiveWork RestoreErrorCode =
  "maintenance.active-work"`. The refusal of active work has its code on main.
- `internal/store/jobstore/rules.go:111`: `checkDispatch` calls `checkFreeze` at line 130
  for phases that change a unit only. The hold of this change reads the same
  transaction, and also refuses a plan of an OpenTofu job.
- `pkg/job/service_start.go:1299`, `waitOf`: a start whose dispatch is refused for a busy
  unit or a manual lock stays `queued` with a wait reason. `pkg/job/reconcile.go:1014`,
  `afterRefusedDispatch`, counts it as a wait.
- `rg -n "skipJobWait|jobWait|job_wait_started_at_ms|restore_job_evidence|restore_job_late_outcomes" pkg internal --glob '*.go'`
  answers nothing (exit 1).
- `rg -n "lock_restore_id|restore_id" internal/store/sqlite/migrations/0168_baseline.sql`
  answers nothing (exit 1). `manual_locks` at line 1410 has no `restore_id` or `job_id`
  column. `pkg/workspace/workspace.go:160` already has `RestoreLockHolder`, and line 172
  has `NewRestoreLock`; the mark columns and the Pulumi manual lock are new.
- `internal/store/jobstore/store.go:343` has `CancelDamaged`. The wait uses this store
  path for a damaged row, and never waits for a row that stays damaged.

## What changes

- A restore without `force` refuses while a job runs, or is about to run, a phase that
  changes resources, state or the code in git (`PhaseKind.Changes()`: `apply` and
  `deliver`), and names each job and its stable unit ID. A damaged row or a hold with no
  known owner is a conservative hold, never a guess. The restore row gets the error code
  `maintenance.active-work`, which a restore row does not have on main.
- A restore with `force` closes admission durably before enumeration: it stores the hold
  on its row under the fence before its first list, also when it finds no job. It requests
  cancellation of each job one time in the normal way, allows final saves, and waits
  until one persisted deadline: the stored start of the wait plus the longest applicable
  grace plus the report time. A takeover keeps the stored deadline and cannot restart the
  clock. A failed cancel, a damaged row and a lost runner do not extend the wait and
  cannot become success. An unavailable store aborts the restore before the swap. A
  cancel, failure or stop with no finish write does not advance the fence.
- While it waits, no new phase that changes a unit dispatches, and no update and no run
  that changes a unit starts. `tofu plan` takes the same lock as `tofu apply`, so it is
  refused too, and the plan of an OpenTofu job stays `queued`. Pulumi previews start. A
  queued job shows the wait reason `restore`. An update that already runs can save and
  end. Each forced restore has this hold, also when it finds no job.
- `POST /maintenance/enter` never cancels a job. It refuses and names the jobs, also with
  `force`, before it cancels an update or releases a lock.
- The enter does not release the workspace lock of a job whose phase changes the unit or
  whose row is missing or damaged, and does not cancel the Pulumi update of such a job.
  The swap carries unresolved holds through the restore for both engines:
  - a marked lock on a restored workspace that a job with no result held, in the old data
    or in the backup, and a marked lock that an earlier restore set;
  - a marked manual lock on a restored Pulumi stack under ADR 213 decision 10 and
    ADR 439. The server sets the lock, its holder cannot remove it, a person with
    `unit:manage` alone cannot remove it, and the old job token does not pass. A manual
    lock of a person keeps its holder, reason and time and gets the mark.
  Only a force-unlock with `unit:write-forced` releases a marked lock. A lock whose
  ownership is not known gets a conservative hold. Lost runners, damaged rows and failed
  cancellations cannot turn into success: the hold stays.
- A missing job page is acceptable only when a minimal durable record survives outside
  the replaced rows. The record holds the job, the attempt, the stable unit ID, the
  actor, the time, the last confirmed state and the result status. The warning, the
  alert and the audit trail stay also when the unit is missing. After the swap the server
  refuses pre-swap signed writes. A verified late outcome is recorded as metadata
  without a change to the restored history. An already accepted recovery artifact stays
  under its original authorization boundary. The absent-job case has an explicit test.
- Stale-write fencing that refuses pre-swap signed writes after the swap is a prerequisite
  before forced continuation is enabled. Forced continuation stays off until it lands.
- The restore shows the wait in the API and in the CLI.
- A lock that a job takes through the OpenTofu HTTP backend stores the job. This is a bug
  fix of its own (issue #5941), and it goes first.
- The TFE API shows the reason of a marked lock, and writes a denial entry for each
  unlock that another holder stops. The 503 envelope of each tool-compatible API keeps the
  fields that the real CLI reads.
- NEW `skipJobWait` and `--skip-job-wait`: force-only, cancel once, warned in the help,
  audited, and go on with no wait.

Not in this change:

- The list of jobs that a restore rolled back.
- The grace as a setting of the runner pool. Its change moves the deadline (see design).
- The console page.

## ADR check

- **ADR 38 decision 5** (not owner-tagged; changed by ADR 42, 48, 70, 151, 210, 212 and 248,
  none of them in this decision, and extended by ADR 459): "The server does not enter
  maintenance mode while an update or a run is active, unless the request sets `force`.
  With `force`, the server cancels the active updates and runs first, and the response
  names them." This change extends it to jobs, adds the durable wait and the hold, the
  maintenance route, and stale-write fencing before forced continuation. **ADR 459 is
  accepted and decided by the project owner on 31 December 2026.** ADR 38 decision 7
  says: "The restore increments the failover version of every namespace. Leases, update
  tokens, locks and upload capabilities from before the restore stop working, so no
  client can write data from before the restore into the restored data." The stale-write
  fencing of this change keeps that rule for the signed writes of a job attempt.
- **ADR 38 decision 9**: "The server leaves maintenance mode when the restore ends, also
  after a failure." It stays.
- **ADR 100 decision 11** (the owner approved the decisions of ADR 100): "A cancel of a job
  that no executor holds ends it `canceled` at once, and cancels its operation in the same
  transaction. A cancel of a running job moves it to `canceling`". The forced restore uses
  this cancel and no other one.
- **ADR 459** (accepted, owner, 2026-12-31) is the decision for this change. Its decision 1
  refuses active changing work without `force`. Decision 2 closes admission durably
  before enumeration, requests cancellation once, allows final saves, and stores one
  deadline. Decision 3 aborts before the swap on an unavailable store and does not advance
  the fence on an abandoned wait. Decision 4 holds new changes. Decision 6 makes the skip
  force-only, warned and audited. Decision 8 keeps the standalone maintenance route from
  canceling a job. Decision 9 carries unresolved holds through the restore for both
  engines, including the marked manual lock on a Pulumi stack, and gives missing
  ownership a conservative hold. Decision 10 keeps the minimal durable record for a
  missing job page, rejects pre-swap signed writes after the swap, records verified late
  outcome metadata without a change to the restored history, and keeps an accepted
  recovery artifact under its original authorization boundary. Decision 11 requires
  stale-write fencing before forced continuation. The owner approved all of it.
- **ADR 439** (accepted; changed by ADR 459 on the owner decision of 2026-12-31):
  Decision 1 (owner): "The state lock stays until a person examines the infrastructure
  and releases the lock with an audited force-unlock." Decision 12 (owner): "The job token
  can still write state under its own lock and release that lock, until the process ends
  or the grace of decision 9 ends". Decision 16.3 (owner): "The release is the audited
  force-unlock". Decision 17 (lead): "The release of the lock of an unknown outcome or of a
  result after the lease needs `unit:write-forced`, for OpenTofu and for Pulumi." So this
  change takes no lock of a job away and cancels no Pulumi update of a job, not before the
  deadline and not after it, and the swap sets the lock of a workspace again (design,
  decisions 6 and 15). A Pulumi stack gets a marked manual lock under ADR 213 decision 10,
  as ADR 459 decision 9 says.
- **ADR 213 decision 10** (owner): "A person can put a manual lock with a reason on one
  unit, one collection or a whole namespace." "The holder removes the lock. A person with
  `unit:manage` on the object of the lock can also remove it, as a force-unlock with an
  audit entry." "A lock request of a tool with the job token of a phase that started
  before the manual lock passes." ADR 459 decision 9 changes these four points for the
  marked manual lock that a restore sets on a Pulumi stack: the server puts it, its
  holder cannot remove it, `unit:manage` alone is not enough, and the old job token does
  not pass. ADR 213's Changed by line records the change, and the owner approved it on
  31 December 2026.
- **ADR 439 decisions 5, 6, 16.1 and 16.2**: Decision 5 (owner): "the server waits at
  most 15 minutes for the evidence". Decision 6 (lead): "The wait starts when the lease
  of the claim expires." Decision 16.1 (lead): "The server accepts the signed result
  until the deadline of decision 6". Decision 16.2 (owner): "The server records this
  result, but the state lock stays held until a person examines the infrastructure". The
  deadline of a forced restore can come before this evidence. The restore then goes on:
  it ends the lease and does not wait for the evidence, with or without `force`, as
  ADR 459 decision 10 changes decision 6. After the restore, each pre-swap signed write is
  refused. Its audit entry keeps the job, the exit code, the time, and whether the state
  was stored. A verified late outcome is metadata and changes no restored history.
- **ADR 439 decisions 15, 16.2 and 16.3** (owner): "The server sends a separate event with
  a high severity", "The page of the unit and the page of the job show a banner until the
  audited force-unlock", and the record of a late result. The mark of the lock carries
  the banner of a workspace, and the restore sends the alert also when the unit is
  missing. A missing job page is acceptable only when the minimal durable record
  survives outside the replaced rows, as ADR 459 decision 10 changes decision 15. The
  record holds job, attempt, stable unit ID, actor, time, last confirmed state and result
  status.
- **ADR 44 decision 4**: the force-unlock of a client-encrypted state needs the forced-write
  switches. This stays.
- **ADR 100 decision 13**: "A phase that changes resources never dispatches again because
  of a restore." This change does not touch it. The hold ends when the restore ends.
- **ADR 103 decision 4** (changed by ADR 141 and others): "While a freeze is active, no
  phase that changes resources, state or the code in git dispatches. The store checks
  this in the transaction of the dispatch. Plans still run." The hold has the same place
  and the same phases. It is no freeze: no person creates it, and no break-glass passes
  it. The hold also refuses an OpenTofu plan, because `tofu plan` takes the lock of its
  workspace and a plan that dispatched would fail with 503.
- **ADR 212 decision 5** (extends ADR 38 decision 9; changed by ADR 365): the start, the
  end and the failure of a restore each write an entry. The entries of this change are
  added.
- **ADR 280 decision 3** (owner): "A restore is a durable operation". The deadline is
  stored, so another instance that takes the restore over keeps it.
- **ADR 72 decision 5** (the project owner decided the ADR): "Control tables stay outside
  the restore swap." The row of the restore and the minimal durable record of a job are
  in control tables, so they stay visible and survive the swap.
- **ADR 17** (the project owner made the decision; ADR 210, 222, 224, 266, 305 and 326
  change or extend it): the skip is a field of the API, and the CLI uses it.
- **ADR 439 decision 9** (owner): "The runner pool sets the grace". The design follows the
  longest grace that applies to the active jobs, so the two fit.
- **ADR 362** (the unit reference uses its stable ID) and **ADR 250** (defense in depth):
  the wait, the warnings, the audit trail and the durable record name the stable unit ID;
  each layer has its own hostile test.

The owner decision of 31 December 2026 resolves the two changes of owner-tagged decisions
that the draft asked about: the marked manual lock on a Pulumi stack (ADR 213 decision 10
for ADR 439 decision 1) and the minimal durable record for a missing job page together
with the late outcome rules (ADR 439 decisions 15 and 16). ADR 459 records the accepted
decision. No code task of this change merges while it contradicts ADR 459.

## Open questions

Open questions: none

Considered and answered by the owner decision of 31 December 2026:

1. Refuse, or cancel and wait, with `force`. Cancel once, wait no longer than one
   persisted deadline, and abort before the swap on an unavailable store. A failed cancel
   is a warning and cannot become success.
2. A damaged job row, a lost runner or missing ownership. It never makes the wait longer
   and never becomes success: the server keeps a conservative hold, never a guess.
3. New work during the wait. The dispatch refuses new phases, and the start of an update
   and the lock of a workspace refuse too, so that people cannot hold the wait open. A
   phase that dispatched before the hold is in the list of the restore, and the restore
   cancels it.
4. The skip. One flag, force-only, warned and audited, right after the wait.
5. The `deliver` phase. It counts, with the existing rule `PhaseKind.Changes()`.
6. The right to cancel. The restore already cancels updates and runs with
   `server:restore`, and with no action on each unit. Jobs follow the same rule. The
   audit entry of each job names the restore and the person who asked for it.
7. A caller with `server:restore` and no `job:read` sees the ID and the stable unit ID of
   a job. The refusal of an enter already shows the unit of each update and run to this
   caller.
8. The database does not answer during the wait. The restore ends `failed` before the
   swap, and no live data changed. An abandoned wait does not advance the fence.
9. A person sees the wait and cannot wait any more. A cancel of the restore ends the wait
   at the next poll or renewal of the restore. The row stays `checking` until the sweep
   marks it `failed`, and a second start before that answers 409. The jobs stay canceled.
   A second start with `--force --skip-job-wait` goes on with them. A second start with no
   skip waits only for the rest of the time of the first cancels. The one cost: the
   second start reads and checks the backup again.
10. The right to cancel without `job:cancel`. The guide says it.
11. The stop of a restore in the wait. It changed nothing live, so it raises no failover
    version, and a tool in its grace can still save its state.
12. `POST /maintenance/enter`. It cancels no job, because a request cannot wait for the
    grace, and because its right is `server:maintenance` and not `server:restore`.
13. The reason of a marked lock. It shows two IDs and no name, also to a person with no
    `job:read`. The IDs give no access.
14. A missing job page. Acceptable only with the minimal durable record outside the
    replaced rows. The warning, the alert and the audit trail stay, also when the unit is
    missing. Pre-swap signed writes are refused after the swap, verified late outcome
    metadata changes no restored history, and an accepted recovery artifact keeps its
    original authorization boundary.
15. Forced continuation. It stays off until stale-write fencing refuses pre-swap signed
    writes after the swap.
16. The second review pass by another provider. The owner dropped it, and #5706 removes
    the rule.

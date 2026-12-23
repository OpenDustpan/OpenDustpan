Issue: #5715 (part of it).

## Why

**Persona: operator.** The operator restores a backup while runners work. On main, the
restore enters maintenance mode with no look at the jobs. A runner that applies a change
then gets 503 for each renewal, loses its claim, and the launcher kills the tool. The
last state of the tool can be lost, and no answer names the job.

The user path after this change:

1. **CLI.** `opendustpan restore --server <url> --backup <id>` stops at a job that changes
   resources, and names the job and its unit. No data changed.
2. **CLI.** The operator waits for the job, or runs the command again with `--force`. The
   server cancels the job in the normal way, and the tool gets the grace to save its state.
3. **CLI.** While the server waits, the command prints the jobs and the end of the wait:
   `waiting for 2 jobs until 2026-12-22T03:40:00Z: job-a (opentofu:acme/network), job-b (pulumi:acme/app/prod)`.
4. **API.** `GET /api/dustpan/v1/restores/{id}` shows the same facts in `jobWait`.
5. The restore goes on when the jobs ended, or at the end of the wait. A job that is
   left is in a warning of the restore and in the audit log. A person who starts an update
   or a run during the wait gets an answer that names the restore as the reason.
6. **CLI.** An operator who cannot wait adds `--skip-job-wait`. Its help says that running
   tools are killed and that their last state can be lost.
7. **Docs page.** `docs/guides/backup-restore-upgrade.md` walks this path, and tells the
   operator to compare the real resources with the restored state after it.

| Error the person may hit | Answer | What helps |
| --- | --- | --- |
| A job changes resources, no `--force` | the restore ends `failed`, code `maintenance.active-work`, with each job | `opendustpan restore ... --force` |
| `--skip-job-wait` with no `--force` | 400 `request.body-invalid`, and a usage error of the CLI that names the flag | the same command with `--force` |
| A new `pulumi up`, `tofu apply` or `tofu plan` during the wait. `pulumi preview` works | 503 `restore.waiting`: `a restore waits for the running work to end, so no new change can start: run the command again after the restore` | the same command after the restore |
| The operator does not want to wait more | the state stays `checking` or `applying` with `jobWait` | `POST /restores/{id}/cancel`, a wait for the state `failed`, then a start with `--skip-job-wait` |

## Evidence (main at f0b1c136)

- `rg -n -i '\bjobs?\b' pkg/maintenance/maintenance.go` answers nothing (exit 1): the enter
  counts updates and runs, and no jobs.
- `pkg/backup/restore_steps.go:713`, `stepEnter`: the step enters maintenance mode with
  `Force` in one call. It has no wait.
- `pkg/runner/coordinator.go:211`: `const SessionCancelBound = GraceChanges + ReportTime`.
  A renewal later than this after the cancel is refused, so the wait has a natural end.
- The switch of `restoreErrorCode` in `pkg/backup` has no case for `maintenance.ErrActiveWork`: a
  restore that active work stopped has an error text and no `errorCode`.
- `internal/store/jobstore/rules.go:76` and `:162`: `checkDispatch` calls `checkFreeze` in
  the transaction of the dispatch, for phases that change a unit only. The hold of this
  change is one more check there.
- `pkg/job/service_start.go:1205`, `waitOf`: a start whose dispatch is refused for a busy
  unit or a manual lock stays `queued` with a wait reason. `job.reconcile` dispatches it later.

## What changes

- The enter of maintenance mode counts each job in a phase that changes resources, state or
  the code in git (`PhaseKind.Changes()`: `apply` and `deliver`). Without `force`, it refuses
  and names them. The restore row gets the error code `maintenance.active-work`, which a
  restore row does not have on main.
- A restore with `force` cancels these jobs before maintenance mode and waits for them until a
  stored deadline. It does not wait longer. An error of the database can still end it, and then
  no live data changed.
- While it waits, no new phase that changes a unit dispatches, and no update and no run that
  changes a unit starts. `tofu plan` takes the same lock as `tofu apply`, so it is refused too, and the plan of an
  OpenTofu job stays `queued`. Pulumi previews start. A queued job shows the wait reason `restore`. An update that
  already runs can save and end. Each forced restore has this hold, also when it finds no job.
- `POST /maintenance/enter` never cancels a job. It refuses and names the jobs, also with `force`.
- The restore shows the wait in the API and in the CLI.
- The swap of each restore sets a marked lock on a restored workspace that a job with no result held, in the old data or in the
  backup. Only a force-unlock releases it. A Pulumi stack gets a manual lock with the same mark. A unit that the backup does not hold gets no lock, and a warning names it.
- A lock that a job takes through the OpenTofu HTTP backend stores the job. This is a bug fix of its own (issue #5941), and it goes first.
- The TFE API shows the reason of a marked lock, and writes a denial entry for each unlock that another holder stops.
- NEW `skipJobWait` and `--skip-job-wait`: cancel, and go on with no wait.

Not in this change:

- The fence in the claim record, the refusal of late writes, and the rule that an apply never
  runs twice after a restore. They protect the jobs that are left at the deadline. They are
  the bug fix of the same issue.
- The list of jobs that a restore rolled back.
- The grace as a setting of the runner pool. Its change moves the deadline (see design).
- The console page.

## ADR check

- **ADR 38 decision 5** (not owner-tagged; changed by ADR 42, 48, 70, 151, 210, 212 and 248,
  none of them in this decision, and extended by ADR 459): "The server does not enter maintenance mode while an update
  or a run is active, unless the request sets `force`. With `force`, the server cancels the
  active updates and runs first, and the response names them." This change extends it to jobs
  and adds the wait. ADR 459 extends decision 5 (lead, 2026-12-22, owner to confirm). **The code waits
  for the yes of the owner to ADR 459.** This proposal can merge before it.
- **ADR 38 decision 9**: "The server leaves maintenance mode when the restore ends, also after
  a failure." It stays.
- **ADR 100 decision 11** (the owner approved the decisions of ADR 100): "A cancel of a job
  that no executor holds ends it `canceled` at once, and cancels its operation in the same
  transaction. A cancel of a running job moves it to `canceling`". The forced restore uses
  this cancel and no other one.
- **ADR 439**: Decision 1 (owner): "The state lock stays until
  a person examines the infrastructure and releases the lock with an audited force-unlock."
  Decision 12 (owner): "The job token can still write state under its own lock and release that
  lock, until the process ends or the grace of decision 9 ends". Decision 16.3 (owner): "The release
  is the audited force-unlock". Decision 17 (lead): "The release of the lock of an unknown
  outcome or of a result after the lease needs `unit:write-forced`, for OpenTofu
  and for Pulumi." So this change takes no lock of a job away and cancels no Pulumi update of a job, not before the
  deadline and not after it, and the swap sets the lock of a workspace again (design, decisions 6 and 15). For a Pulumi
  stack nothing equal exists on main. The swap sets a marked manual lock on it, and ADR 459 question 1 asks the owner about this.
- **ADR 213 decision 10** (owner): "A person can put a manual lock with a reason on one unit, one collection or a whole namespace." "The holder removes the lock. A person with `unit:manage` on the object of the lock can also remove it, as a force-unlock with an audit entry."
  "A lock request of a tool with the job token of a phase that started before the manual lock passes."
  The marked manual lock on a Pulumi stack changes all four: the server puts it, its holder cannot remove it, `unit:manage` alone is not enough, and the old job token does not pass. ADR 459 question 1 asks the owner.
- **ADR 439 decisions 5, 6, 16.1 and 16.2**: Decision 5 (owner): "the server waits at most 15 minutes for the evidence". Decision 6
  (lead): "The wait starts when the lease of the claim expires." Decision 16.1 (lead): "The server accepts the signed
  result until the deadline of decision 6". Decision 16.2 (owner): "The server records this result, but the state
  lock stays held until a person examines the infrastructure". The deadline of a forced restore can come before this evidence.
  The restore then goes on: it ends the lease and does not wait for the evidence. After the restore, each late result
  is refused, and its audit entry keeps its content. The marked lock stays until a person releases it. ADR 459 decision 10 changes decisions 6 and 16.
- **ADR 439 decisions 15, 16.2 and 16.3** (owner): "The server sends a separate event with a high severity", "The page of the unit and
  the page of the job show a banner until the audited force-unlock", and the record of a late result. The mark of the lock carries the banner of a
  workspace, and the restore sends the alert. A job that the backup does not hold has no page and no record, which changes decision 15. ADR 459 question 2 asks the owner.
- **ADR 44 decision 4**: the force-unlock of a client-encrypted state needs the forced-write switches. This stays.
- **ADR 100 decision 13**: "A phase that changes resources never dispatches again because of a
  restore." This change does not touch it. The hold ends when the restore ends.
- **ADR 103 decision 4** (changed by ADR 141 and others): "While a freeze is active, no phase
  that changes resources, state or the code in git dispatches. The store checks this in the
  transaction of the dispatch. Plans still run." The hold has the same place and the same
  phases. It is no freeze: no person creates it, and no break-glass passes it.
- **ADR 212 decision 5** (extends ADR 38 decision 9; changed by ADR 365): the start, the end
  and the failure of a restore each write an entry. The entries of this change are added.
- **ADR 280 decision 3** (owner): "A restore is a durable operation". The deadline is stored,
  so another instance that takes the restore over keeps it.
- **ADR 72 decision 5** (the project owner decided the ADR): "Control tables stay outside the restore swap." The row of the restore
  is in such a table, so the wait stays visible after the swap.
- **ADR 17** (the project owner made the decision; ADR 210, 222, 224, 266, 305 and 326 change or extend it): the skip is a field of the API, and the CLI uses it.
- **ADR 439 decision 9** (owner): "The runner pool sets the
  grace". The design follows the longest grace in use, so the two fit.

Two changes of owner-tagged decisions and one gap: the marked manual lock on a Pulumi stack, which changes ADR 213 decision 10 in four points (for ADR 439 decision 1), the late result that a restore refuses (ADR 439 decision 16), and the banner and the late result of a job that
the backup does not hold (ADR 439 decisions 15, 16.2 and 16.3). ADR 459 asks the owner about all three, and no code of this change merges before the answers.

## Open questions

none

Considered:

1. Refuse, or cancel and wait, with `force`. Cancel, and wait no longer than a fixed deadline.
   A failed cancel of a job is a warning. A database that is down can end the restore, and then
   nothing live changed (lead, 2026-12-22).
2. A damaged job row or a lost runner. It never blocks a forced restore: the restore can be the
   repair of that row (lead, 2026-12-22).
3. New work during the wait. The dispatch refuses new phases, and the start of an update and the
   lock of a workspace refuse too, so that people cannot hold the wait open (lead, 2026-12-22). A check at the claim is not
   necessary: a phase that dispatched before the hold is in the list of the restore, and the
   restore cancels it.
4. The skip. One flag, right after the wait, with its own audit entry (lead, 2026-12-22).
5. The `deliver` phase. It counts, with the existing rule `PhaseKind.Changes()` (lead,
   2026-12-22).
6. The right to cancel. The restore already cancels updates and runs with `server:restore`, and
   with no action on each unit. Jobs follow the same rule. The audit entry of each job names
   the restore and the person who asked for it.
7. A caller with `server:restore` and no `job:read` sees the ID and the unit of a job. The
   refusal of an enter already shows the unit of each update and run to this caller.
8. The database does not answer during the wait. This is an error of the step. After 5 of them the restore
   ends `failed`, and no live data changed. This is not a damaged list, and it must not kill an apply.
9. A person sees the wait and cannot wait any more. A cancel of the restore ends the wait at the next
   poll or renewal of the restore. The row stays `checking` until the sweep marks it `failed`, and a
   second start before that answers 409. The jobs stay canceled. A second start with
   `--skip-job-wait` goes on with them. A second start with no skip waits only for the rest of the
   time of the first cancels. The one cost: the second start reads and checks the backup again. So a
   restore that waits needs no flag of its own, and the guide says it.
10. The right to cancel without `job:cancel`. The guide says it (lead, 2026-12-22).
11. The stop of a restore in the wait. It changed nothing live, so it raises no failover version, and
   a tool in its grace can still save its state (lead, 2026-12-22).
12. `POST /maintenance/enter`. It cancels no job, because a request cannot wait for the grace, and
   because its right is `server:maintenance` and not `server:restore` (lead, 2026-12-22).
13. The reason of a marked lock. It shows two IDs and no name, also to a person with no `job:read`. The IDs give no access.
14. The second review pass by another provider. The owner dropped it, and #5706 removes the rule.

# 459. A forced restore cancels the jobs, waits, and goes on

Status: proposed · 2026-12-22. The lead proposes it. The project owner did not decide it yet

Changes:

- Extends ADR 38 decision 5: the jobs, the wait of a forced restore, the hold of new changes, and the skip.

## Context

ADR 38 decision 5 says that the server does not enter maintenance mode while an
update or a run is active, unless the request sets `force`. It is older than the
jobs and names none.

In maintenance mode, the server refuses the renewals of a runner. The runner
loses its claim and kills the tool. The last state of the tool can be lost. A
cancel before maintenance mode gives the tool its grace. But a wait with no end
can block the restore that repairs the installation.

## Decision

1. **Without `force` (lead, 2026-12-22, owner to confirm).** The server does not
   enter maintenance mode while a job runs, or is about to run, a phase that
   changes resources, state or the code in git. The answer names each job.
2. **With `force` (lead, 2026-12-22, owner to confirm).** The restore cancels
   these jobs in the normal way before maintenance mode. It lists the jobs
   again and cancels new ones. It does not wait longer than one stored deadline: the
   longest grace in use plus the report time, from the stored start of the wait.
   The restore stores this start before its first list of the jobs. If the
   cancel of a job fails, the restore names the job in a warning and goes on at the
   deadline. A job row that the server cannot read and a lost runner do not stop it. A warning
   and the audit log name each job that still runs.
3. **An end before maintenance mode (lead, 2026-12-22, owner to confirm).** A forced
   restore can still end with an error of the database or by a cancel. In the wait it
   changed no live data, so it raises no failover version, and a tool in its
   grace can still save its state. The canceled jobs stay canceled.
4. **No new change during the wait (lead, 2026-12-22, owner to confirm).** While
   the forced restore waits, no phase of a job that changes a unit dispatches, and no
   update and no run that changes a unit starts. `tofu plan` takes the same lock as
   `tofu apply`, so the server refuses it too, and the plan of an OpenTofu job stays queued.
   Pulumi previews start. A job shows that it waits
   for a restore. The CLI user gets an answer that names the restore. An update or a run that
   already started can save and end. Each forced restore that replaces the data stops new
   changes, also when it finds no job.
5. **A visible wait (lead, 2026-12-22, owner to confirm).** The API and the
   command show the jobs and the end of the wait.
6. **The skip (lead, 2026-12-22, owner to confirm).** One explicit option goes on
   with no wait. Its help says that the skip kills running tools and can lose their
   last state. The server writes an audit entry.
7. **The right to cancel (lead, 2026-12-22, owner to confirm).** A forced restore
   needs `server:restore` and no `job:cancel`, as for updates and runs. The guide
   says so.
8. **The maintenance route (lead, 2026-12-22, owner to confirm).** `POST /maintenance/enter`
   never cancels a job. It refuses and names the jobs, also with `force`. It lists the
   jobs before it cancels an update or releases a lock.
9. **The locks of jobs (lead, 2026-12-22, owner to confirm).** The enter of a forced restore does not
   release the workspace lock of a job whose phase changes the unit, and does not cancel the Pulumi update of such a job.
   The swap releases every lock in the restored data. In the same transaction, it then sets a new lock on each
   restored workspace that such a job held. The lock names the restore and the job. Only a person with
   `unit:write-forced` releases it. When the backup does not hold the workspace, there is no lock, and the restore names it.
10. **A Pulumi stack gets no such lock (question to the owner).** Only a running update holds a stack, and the
    updates come from the backup. So after the restore, nothing holds the stack of a job that gave no result, and a
    person can start an update at once. ADR 439 decision 1 asks for a held lock, so this is a gap. The restore names each
    such stack in a warning. The nearest tool is a manual lock on the stack, which stops a new update. But its
    release needs `unit:manage` and not `unit:write-forced`, and a stack can hold only one manual lock. **The question: is
    the warning enough, or must the swap put a manual lock on the stack?** The lead proposes the warning for now.

## Consequences

- A forced restore can take the whole wait when a runner does not answer. No team can
  start a change or run `tofu plan` in that time.
- The wait is at most 12 minutes today: 10 minutes of grace and 2 minutes of report time. It can be
  32 minutes when a runner pool sets the longest grace of ADR 439.
- No break-glass passes the stop of new changes. For an emergency change, a person must first cancel the restore.
- An OpenTofu plan that dispatched before the stop of new changes, and that asks for its lock after it, can fail with 503.
- ADR 439 lets the evidence of the end of a job arrive up to 15 minutes late. A forced restore can go on before
  that. Then the restored data decides, and the evidence of a job that the backup does not hold changes nothing.
- When no worker of the server runs, a stopped restore keeps new changes out until a
  worker runs again.
- A job can start after `POST /maintenance/enter` listed the jobs and before it writes the
  mode. The server then goes back to normal mode, and the answer also names the updates that it
  canceled.
- A job that still runs at the deadline can write late. The fence of its
  claim must refuse these writes. This is a separate change.
- A person who starts a forced restore can stop the work of teams on whose
  units the person has no right.

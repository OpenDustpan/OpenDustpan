# 459. A forced restore cancels the jobs, waits, and goes on

Status: accepted · 2026-12-22. The lead decided it. The project owner has yet to confirm it.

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
   again and cancels new ones. It waits at most until one stored deadline: the
   longest grace in use plus the report time, from the first cancel. Then it goes
   on in every case.
3. **Nothing blocks a forced restore (lead, 2026-12-22, owner to confirm).** A job
   row that the server cannot read and a lost runner do not stop it. A warning
   of the restore and the audit log name each job that still runs.
4. **No new change during the wait (lead, 2026-12-22, owner to confirm).** While
   the forced restore waits, no phase that changes a unit dispatches. The job
   shows that it waits for a restore.
5. **A visible wait (lead, 2026-12-22, owner to confirm).** The API and the
   command show the jobs and the end of the wait.
6. **The skip (lead, 2026-12-22, owner to confirm).** One explicit option goes on
   with no wait. Its help says that the skip kills running tools and can lose their
   last state. The server writes an audit entry.
7. **The right to cancel (lead, 2026-12-22, owner to confirm).** A forced restore
   needs `server:restore` and no `job:cancel`, as for updates and runs. The guide
   says so.

## Consequences

- A forced restore can take the whole wait when a runner does not answer.
- A job that still runs at the deadline can write late. The fence of its
  claim must refuse these writes. This is a separate change.
- A person who starts a forced restore can stop the work of teams on whose
  units the person has no right.

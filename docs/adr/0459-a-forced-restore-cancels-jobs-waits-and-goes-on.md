# 459. A forced restore cancels the jobs, waits, and goes on

Status: accepted · 2026-12-31. Decided by the project owner on 31 December 2026

Changes:

- Extends ADR 38 decision 5: the jobs, the durable wait, the hold of new changes and the skip. It also extends the maintenance route and stale-write fencing before forced continuation.
- Changes ADR 213 decision 10: a restore sets a marked manual lock on a Pulumi stack under this ADR.
- Changes ADR 439 decision 6: a restore ends the lease of the claim and does not wait for evidence of the end.
- Changes ADR 439 decision 15: a missing job page needs a minimal durable record outside the replaced rows. The warning, the alert and the audit trail stay.
- Changes ADR 439 decision 16: after the swap the server refuses pre-swap signed writes. It records verified late outcome metadata without a change to the restored history. It keeps an accepted recovery artifact under its original authorization boundary.

## Context

ADR 38 decision 5 says that the server does not enter maintenance mode while an
update or a run is active, unless the request sets `force`. It is older than the
jobs. In maintenance mode a runner cannot renew its claim, so it kills the tool, and
the last state of the tool can be lost. But a wait with no end can block the
restore that repairs the installation.

The project owner approved this decision on 31 December 2026. The owner answered
the two questions of the draft:

- A restored Pulumi stack gets a manual recovery lock with a mark, under
  ADR 213 and ADR 439. Only a force-unlock with `unit:write-forced` releases it.
- A missing job page is acceptable only when a minimal durable record survives
  outside the replaced rows. The warning, the alert and the audit trail stay
  also when the unit is missing.

The owner also required these rules. A normal restore refuses and names active
changing work. A forced restore closes admission durably before it enumerates
the jobs and uses one persisted deadline. A takeover cannot restart the clock.
The skip is force-only, warned and audited. The standalone maintenance entry
never cancels these jobs. An unavailable store stops the restore before the
swap. An abandoned wait does not advance the fence. Unresolved holds go
through the restore for both engines. Lost runners, damaged rows and failed
cancellations cannot become success. Missing ownership gets a conservative
hold, never a guess. Stale-write fencing comes before forced continuation. The
absent-job case has its own test.

## Decision

1. **Without `force`.** The server does not enter maintenance mode while a job
   runs, or is about to run, a phase that changes resources, state or the code
   in git. The answer names each job. A damaged row or a hold whose ownership
   is not known counts as changing work: the server keeps a conservative hold
   and does not guess a plan phase or a released lock.
2. **With `force`.** The restore closes admission durably before it enumerates
   the jobs: it stores the hold under the fence of its step before its first
   list, also when it finds no job. It requests cancellation of each job one
   time in the normal way, and allows the final saves of a job in its grace.
   It waits until one persisted deadline: the stored start of the wait plus the
   longest applicable grace plus the report time. The stored deadline is on the
   restore row, and a takeover keeps it and does not restart the clock. A
   failed cancel, a row that the server cannot read and a lost runner do not
   make the wait longer, and they cannot turn into success. A warning and the
   audit log name each job that still runs or whose cancel failed.
3. **An end in the wait.** An error of the database or a cancel can end the
   restore before the swap. It changed no live data and raises no failover
   version, so a tool in its grace can still save its state. The canceled jobs
   stay canceled. A store that does not answer aborts the restore before the
   swap: the restore never swaps while it cannot durably read or store its
   state. An abandoned wait does not advance the fence.
4. **No new change during the wait.** No phase that changes a unit dispatches, and no update and no run that
   changes a unit starts, also when the restore finds no job. `tofu plan` takes the lock of `tofu apply`,
   so the server refuses it too. Pulumi previews start. Work that already started can save and end.
5. **A visible wait.** The API and the command show the jobs and the end of the wait.
6. **The skip.** One explicit option goes on with no wait. It needs `force`. Its help says that running tools are killed and that
   their last state can be lost. The server writes an audit entry that names the person and the jobs.
7. **The right to cancel.** A forced restore needs `server:restore` and no `job:cancel`, as for updates and runs.
8. **The maintenance route.** `POST /maintenance/enter` never cancels a job. It refuses and names the jobs, also with `force`, before it cancels an update or releases a lock.
9. **The hold of a job with no result.** The enter does not release the workspace lock of a job whose phase changes
   the unit, or whose job row is missing or damaged, and does not cancel the Pulumi update of such a job. A lock whose
   ownership is not known gets a conservative hold.
   The swap then sets a marked lock on the restored workspace, from the old data and from the backup. No tool, no holder
   and no later restore ends a marked lock. Only a force-unlock with `unit:write-forced` does.
   A Pulumi stack gets a manual lock with the same mark under ADR 213 decision 10: the server sets the lock, the holder
   cannot remove it, a person with `unit:manage` alone cannot remove it, and the job token of a phase that started before
   the lock does not pass. A manual lock that a person set before keeps its holder, reason and time and gets the mark.
   The mark also outlives the end of an import (ADR 241). The restore carries unresolved holds through the swap for both
   engines, from the old data and from the backup. Lost runners, damaged rows and failed cancellations cannot turn into
   success: the hold stays until a person examines the infrastructure and releases it. The restore names each unit that
   cannot have the lock and sends the warning and the alert also when the unit is missing.
   The lock for a job that already ran at the time of the backup does not wait for this ADR. It follows from ADR 439 decision 1 alone,
   and #6099 builds it.
10. **A late result and a missing job page, after each restore.** The wait of decision 2 comes before maintenance mode.
    A signed result that arrives in it counts. ADR 439 decision 6 has another wait: at most 15 minutes from the end of
    the lease, for the evidence of the end. A restore ends the lease and does not wait for this evidence, with or without
    `force`. After the swap the server refuses each pre-swap signed write, also when it comes before a former deadline.
    The audit entry keeps the job, the exit code, the time, and whether the state was stored. A verified late outcome
    is recorded as metadata, with the job, the attempt, the stable unit ID, the actor, the time, the last confirmed state
    and the result status. It does not change the restored history, the restored job page or the restored state. The
    lock of decision 9 stays.
    A missing job page is acceptable only when that minimal durable record survives outside the replaced rows. The
    record holds the job, the attempt, the stable unit ID, the actor, the time, the last confirmed state and the result
    status. The warning, the alert and the audit trail stay also when the unit is missing. An already accepted recovery
    artifact stays under its original authorization boundary: the restore does not remove it, change it, install it or
    widen access to it. The absent-job case has an explicit test.
11. **Stale-write fencing before forced continuation.** The server refuses each pre-swap signed write after the swap
    before it enables forced continuation. While stale-write fencing is not in place and tested, forced continuation
    stays off.

## Consequences

- The wait is at most 12 minutes today, and 32 minutes when a pool sets the longest grace of ADR 439. No team can start a change or
  run `tofu plan` in that time.
- No break-glass passes the stop of new changes. An emergency change needs a cancel of the restore first.
- An OpenTofu plan that dispatched before the wait and asks for its lock in it can fail with 503.
- After a restore, a missing job page has a minimal durable record outside the replaced rows. The warning, the alert
  and the audit trail stay, also when the unit is missing. A verified late outcome changes no restored history.
- A recovery artifact that was accepted before the restore keeps its original authorization boundary.
- Forced continuation stays off until stale-write fencing refuses pre-swap signed writes after the swap.
- When no worker of the server runs, a stopped restore keeps new changes out until one runs again.
- A job that still runs at the deadline can write late. Stale-write fencing must refuse this before forced continuation
  is enabled.
- A person who starts a forced restore can stop the work of teams on whose units the person has no right.

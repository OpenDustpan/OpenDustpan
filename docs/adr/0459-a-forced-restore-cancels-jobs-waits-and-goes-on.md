# 459. A forced restore cancels the jobs, waits, and goes on

Status: proposed · 2026-12-22. The lead proposes it. The project owner did not decide it yet

Changes:

- Extends ADR 38 decision 5: the jobs, the wait, the hold of new changes, the skip, and the lock after the swap.
- Changes ADR 213 decision 10: option B of question 1 gives the four points of the manual lock that the server sets.
- Changes ADR 439 decision 6: a restore ends the lease of the claim and does not wait for the evidence of the end.
- Changes ADR 439 decision 15: a job that the backup does not hold has no page, so only its unit shows the banner.
- Changes ADR 439 decision 16: after a restore, the server refuses a late signed result (16.1), so the job does not record it (16.2).

## Context

ADR 38 decision 5 says that the server does not enter maintenance mode while an
update or a run is active, unless the request sets `force`. It is older than the
jobs. In maintenance mode a runner cannot renew its claim, so it kills the tool, and
the last state of the tool can be lost. But a wait with no end can block the
restore that repairs the installation.

## Questions to the owner

Decisions 1 to 10 need one yes. The two gaps below need an answer.

**Question 1. What holds a Pulumi stack after the restore?** ADR 439 decision 1 asks for a
lock until a person examined the infrastructure. A workspace gets it (decision 9). A stack has no
such lock: only a running update or a manual lock stops a new update. When the backup is older
than the update of the job, no update holds the stack.

| Option | Effect |
| --- | --- |
| A. A warning only | The restore names the stack and the job. The next update can run on the old checkpoint and create resources again. |
| B. A manual lock from the server (recommended) | No update starts, also not from the old job. The lock names the restore and the job. Only a force-unlock with `unit:write-forced` removes it. |

The lead recommends B. When the outcome is not known, the safe side is a stack that a person must release.
The cost is a stopped team until a person examines the stack.

B changes ADR 213 decision 10, an owner decision, in four points, for this lock only:

| ADR 213 decision 10 | With B |
| --- | --- |
| "A person can put a manual lock with a reason on one unit, one collection or a whole namespace." | The server puts this lock. |
| "A person with `unit:manage` on the object of the lock can also remove it, as a force-unlock with an audit entry." | The force-unlock also needs `unit:write-forced`. |
| "The holder removes the lock." | The holder cannot remove it. A manual lock that a person put before keeps its holder and reason and gets the mark. That person cannot remove it alone. |
| "A lock request of a tool with the job token of a phase that started before the manual lock passes." | The job token of such a phase does not pass. |

**Who can release the lock.** The built-in roles `admin`, `account-administrator` and `site-administrator`, when the grant covers
the stack, the administrator of the installation, and a custom role with `unit:manage` and `unit:write-forced`. The roles `maintainer`
and `installation-operator` do not have `unit:write-forced`, so a person with only one of them cannot release it.

The mark also outlives the end of an import (ADR 241), whose lock is not in the store yet.

**Question 2. Can a restore lose the record of the job?** ADR 439 decisions 15, 16.2 and 16.3 ask for an alert, for
banners on the unit and on the job, and for the record of a late result. When the backup does not hold
the job, no page of the job exists and nothing can record its result. The lead recommends yes: the workspace shows the
banner from its lock, the restore sends the alert for each unit, and decision 10 applies to a late result.

## Decision

Each decision is from the lead (2026-12-22, owner to confirm).

1. **Without `force`.** The server does not enter maintenance mode while a job runs, or is about
   to run, a phase that changes resources, state or the code in git. The answer names each job.
2. **With `force`.** The restore cancels these jobs in the normal way before maintenance mode, and
   waits for them until one stored deadline: the longest grace in use plus the report time, from the stored
   start of the wait. A failed cancel, a row that the server cannot read and a lost runner do not make it
   longer. A warning and the audit log name each job that still runs.
3. **An end in the wait.** An error of the database or a cancel can end the restore. It changed no live
   data and raises no failover version, so a tool in its grace can still save its state. The canceled jobs stay canceled.
4. **No new change during the wait.** No phase that changes a unit dispatches, and no update and no run that
   changes a unit starts, also when the restore finds no job. `tofu plan` takes the lock of `tofu apply`,
   so the server refuses it too. Pulumi previews start. Work that already started can save and end.
5. **A visible wait.** The API and the command show the jobs and the end of the wait.
6. **The skip.** One explicit option goes on with no wait. Its help says that running tools are killed and that
   their last state can be lost. The server writes an audit entry.
7. **The right to cancel.** A forced restore needs `server:restore` and no `job:cancel`, as for updates and runs.
8. **The maintenance route.** `POST /maintenance/enter` never cancels a job. It refuses and names the jobs, also with `force`.
9. **The lock of a job with no result.** The enter does not release the workspace lock of a job whose phase changes
   the unit, and does not cancel the Pulumi update of such a job. The swap then sets a marked lock on the restored
   workspace, from the old data and from the backup. No tool, no holder and no later restore ends a marked
   lock. Only a force-unlock with `unit:write-forced` does. A Pulumi stack gets what the answer to question 1 says.
   The restore names each unit that cannot have the lock.
   The lock for a job that already ran at the time of the backup does not wait for this ADR. It follows from ADR 439 decision 1 alone,
   and #6099 builds it.
10. **A late result, after each restore.** The wait of decision 2 comes before maintenance mode. A signed result that arrives in it counts.
    ADR 439 decision 6 has another wait: at most 15 minutes from the end of the lease, for the evidence of the end. A restore ends the
    lease and does not wait for this evidence, with or without `force`. The job has ended then, so the server refuses a signed result that
    comes later. The audit entry keeps its content: the job, the exit code, the time, and whether the state was stored. The lock of decision 9 stays.

## Consequences

- The wait is at most 12 minutes today, and 32 minutes when a pool sets the longest grace of ADR 439. No team can start a change or
  run `tofu plan` in that time.
- No break-glass passes the stop of new changes. An emergency change needs a cancel of the restore first.
- An OpenTofu plan that dispatched before the wait and asks for its lock in it can fail with 503.
- After a restore, the page of a job does not show a result that came late. A person finds it in the audit log.
- When no worker of the server runs, a stopped restore keeps new changes out until one runs again.
- A job that still runs at the deadline can write late. The fence of its claim must refuse this. It is a separate change.
- A person who starts a forced restore can stop the work of teams on whose units the person has no right.

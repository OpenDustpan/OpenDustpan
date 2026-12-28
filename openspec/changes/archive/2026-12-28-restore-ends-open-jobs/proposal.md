## Why

An operator restores a backup. The backup can hold a job that a person canceled, or that ran to its end, after the backup. After the restore that job is open again, with its approvals.

Evidence on main: the swap of a restore does not change a row of `jobs`. The next reconcile finds the queued apply, sees that the state is the state that its plan read, and dispatches it. So a restore can start an apply with no new act of a person. See issue 6099.

A second case: the backup was made while an apply ran. The state of the backup does not hold what that apply did, and the restore releases the lock of the workspace. The next `tofu apply` works on a state that is not true.

## User path

1. The operator starts the restore with `opendustpan restore` or `POST /api/dustpan/v1/restores`.
2. The answer of the restore shows `jobs`: how many jobs ended `canceled`, how many ended `failed`, and how many workspaces stay locked. The command prints the same counts.
3. A developer opens a job that ended. The reason says that a restore ended it and to start a new job. The field `restored` names the restore, its time and the state of the job in the backup.
4. A developer who runs `tofu apply` on a locked workspace gets a refusal with the lock ID. The workspace names the holder and the reason of the lock: the restore and the job. The person examines the resources, then runs `tofu force-unlock <lock id>`.
5. A runner that still works on such a job gets a refusal that names the restore. The audit log keeps the exit code or the outcome that it reported.

The console needs no change to show the reason of the job and the lock.

## What changes

- The swap of a restore ends each open apply, each open destroy and each open write-back that is not yet in git. A job whose change did not begin ends `canceled` when no runner had it, and `failed` when a runner had it. A job whose change began ends `failed`, and its reason says that the result is not known.
- The swap starts the cleanup of a write-back that a claim had and that opens a review request.
- The swap locks the workspace of a job whose change began. Only a force-unlock ends that lock. A later restore keeps it.
- A plan, a refresh and a drift check stay open. They change nothing.
- Each open job gets the mark of the restore.
- The restore record, the answer of the API and the audit log hold the counts.
- The server refuses the late report of a runner and records its result.

## ADR check

- ADR 439, decision 1 (owner): "The state lock stays until a person examines the infrastructure and releases the lock with an audited force-unlock. The server never starts the command again." This change applies the decision to a job that a restore cut. The index names no later change of ADR 439.
- ADR 38, decision 7 (not owner-tagged): "Leases, update tokens, locks and upload capabilities from before the restore stop working, so no client can write data from before the restore into the restored data." This stays true. The restore releases each lock of the backup. The lock that it sets is a new lock with a new ID, and no client holds it.

No conflict with an owner-tagged decision.

## Open questions

none

Considered:

- Can a restore keep a queued apply? No. Nobody can know from the backup if a person canceled it later.
- Does the lock need a column? No. The holder `housekeeping:restore` is the mark, and no principal can have it. See the design.
- A stack of the Pulumi CLI: this change ends its job and sets no lock, because the lock of a stack is a running update. The rule for that lock is a separate decision and not part of this change.
- Which jobs exist today: the server starts plan jobs, drift checks and write-backs, and no apply and no destroy yet (`checkPlanRequest` and `editPlanner` in `pkg/dustpan`). The rule covers all of them, so the change that starts applies needs no new rule for a restore.
- A pipeline outside the server that applies with no person: a restore cannot stop it. The guide says to stop it before the restore.
- An apply that runs during the restore and that the backup does not hold, or holds only as queued: not part of this change. The guide says what to examine.

## Capabilities

- `jobs`: modified.
- `server-restore`: modified.

## Why

An operator restores a backup with force while an apply runs. The backup holds that job as queued. After the restore the job is `canceled`, and its reason says only that it can have run after the backup. The server had the exact fact in the data that it replaced: the job was running, and its step `apply` had begun. The swap drops that fact.

Evidence: `jobstore.EndRestored` reads only the restored rows, and `rg -n 'previous.*jobs|live\.jobs' internal/store/postgres/restore*.go internal/store/sqlite/restore*.go` gives no line before this change. So `Job.AfterRestore` cannot know that the job ran.

A second gap: the workspace service refuses a job that force-unlocks the lock of a restore, and that refusal writes no audit entry when the check of the handler did not stop the job first.

## User path

1. The operator restores a backup with `opendustpan restore --force` while an apply runs.
2. The answer counts the job in `failed`.
3. A developer opens the job. It is `failed`. The reason names the step that had begun when the restore replaced the data, and says that the result is not known. The field `restored.live` holds the state and the step.
4. The developer examines the resources and starts a new job.

## What changes

- The swap reads the open jobs of the live data in its own transaction. The mark of the restore stores the live state and the step of a job whose change ran, and the branch of a write-back whose commit had begun.
- Such a job ends `failed` and not `canceled`. When its change had begun, or when its live record does not decode, the restore locks its OpenTofu workspace.
- A live record that does not decode does not stop the restore. The mark says that the state is not known.
- The refusal of a job that force-unlocks the lock of a restore writes one denied audit entry.

## ADR check

- ADR 439, decision 1 (owner): "The state lock stays until a person examines the infrastructure and releases the lock with an audited force-unlock. The server never starts the command again." This change starts no command and releases no lock. It sets the lock also when the change began only on the live server, so a person examines the workspace first.
- ADR 250: "Fail closed and record: an unknown value, a parse error, missing configuration or a dependency error means deny. Every denial and every use of a privilege goes to the audit log." The new denied entry applies it.

No conflict with an owner-tagged decision.

## Open questions

none

Considered:

- Can the job stay `canceled`? No. `canceled` tells a person that nothing changed, and the server knows that a change ran.
- A job that ran after the backup and that the backup does not hold: not part of this change. The restore removes the job, so no record can hold the mark.
- A lock on the workspace of a job that the backup does not hold: not part of this change. The guide says that such a workspace gets no lock.
- The counts in a check-only restore: not part of this change. Such a restore does not run the swap, and it gives no count of jobs today.
- A second restore of the same backup: the live job has ended by then, so the job has no `live` after it. The mark describes the last restore.
- An event at the start of maintenance mode names the jobs that run at that time. This change writes no second event. A job can end between that time and the swap, so the mark is the later record, and the guide says so.
- Compatibility: `git tag` holds no version with the mark of a restore, so a stored mark needs no conversion.

## Capabilities

- `jobs`: modified.
- `server-restore`: modified.

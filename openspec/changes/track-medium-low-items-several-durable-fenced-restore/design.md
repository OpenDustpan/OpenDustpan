## Context

A restore must survive the death of the worker that holds it, and a worker that lost its claim must change nothing. A restore that fails after its swap must not let a replacement worker convert the failure to success, and its unchecked live data must keep maintenance mode until a verified restore or an authorized explicit override. The owner approved RFC 151 option B with a controlled override and ADR 471 on 31 December 2026.

## Decisions

1. **The claim is checked at each write.** The swap checks the claim in its own transaction. On PostgreSQL the drops of the areas do too. Four writes have no such transaction: the copy into a staging area, the write of a live blob, the delete of a temporary blob key, and, on SQLite, the removal of the file of an area. The first three call `CheckRestoreFence` just before they write. The removal on SQLite runs after a transaction that checks the claim, and the record of the step after it checks the claim again. This check cannot close the time between the check and the write, so the design does not rely on it alone. An area carries the claim token in its name, the record of the stage step is fenced, a live blob is never overwritten, and a temporary key carries the claim token.
2. **A row that ended does not stop the cleanup.** `CheckRestoreFence` checks the claim first and the row second. So `ErrRestoreNotRunning` comes only for a live claim. The cleanup continues on it, because a cleanup after the end of the row must still remove what the restore left. The stage step ends on it.
3. **No answer for a background wait.** The restore row holds the reason and the count of the waits of the cleanup. No request answers 503 for such a wait.
4. **The swap will check for a revoked right (lead, 2026-12-22).** Main does not do this yet: task 5.1 adds it. The right `server:restore` is checked at the start and at the cancel. The right `server:restore-access` is read one time, at the start, and the operation stores the result. The swap replaces each access table on the strength of that stored result. So the swap will check both rights again, in its own transaction, before it changes data. It will refuse when the right was revoked: an administrator who removes a compromised person expects that the restore of that person ends. It will not refuse when the right only expired: an expired temporary administrator must not break a restore in a disaster. An error of the check will stop the restore before the swap.
5. **The revoke of an access token does not stop a restore.** The right belongs to the principal, not to the token. Task 5.2 will put the ID of the token that started the restore on the restore row and in the audit entry, so a person who revokes a stolen token can find the restore and cancel it. The guide will say so. Main has neither yet.
6. **Persist failure before cleanup (owner, 2026-12-31).** After the swap, the guarded step records the failure under the claim, as a record-only step of the operation, before the audit entry, the cleanup and the end of the row. A replacement worker reads that record and ends the restore failed. A record that does not decode counts as a failure. Only a worker that holds the swap record but no failure record can end the restore succeeded, after its checks run again.
7. **Mark swapped data unchecked atomically (owner, 2026-12-31).** The swap transaction marks the restore row unchecked. The transaction that records passing checks clears the mark. The mark is the source of the maintenance hold: the end of a restore, a leave, the automatic leave of the audit chain and the sweep of ended operations all read it.
8. **Keep maintenance until checks pass (owner, 2026-12-31).** A failure or cancel before the swap or after the checks pass can leave the restore-owned mode. A failure between the swap and the end of the checks keeps it. A mode that an operator entered stays. While the checks run, no leave succeeds. After failed validation the preferred way out is a verified restore.
9. **Controlled override (owner, 2026-12-31).** An explicit leave of unchecked data needs the action `server:maintenance`, names the exact failed restore ID and compares it in the transaction that ends the mode. The audit entry records the person, the restore, the code and the acknowledged risk. The override does not validate the data. The failed status and the visible warning stay. The server never describes the override as validation. Health probes disclose no restore details.

## Layers (defense in depth)

| Layer | Guard | Test |
| --- | --- | --- |
| boundary check | The handler checks the right and the presence of a worker before the insert. | `TestRestoreStartRefusedAfterRightRevoked`, `TestStartRestoreNeedsAWorker` |
| encode or contain | The store makes the area name from a checked restore ID and token. | `testRestoreStagingNameHostileInputRefused` on both stores |
| limit | The cleanup waits 5 s in one try and 10 times in all. | `TestDropOldLiveSchemaStopsAtDeferralLimit` |
| authorize at point of use | Start and cancel check the right at each request. | `TestRestoreStartRefusedAfterRightRevoked`, `TestRestoreCancelRefusedAfterRightRevoked` |
| fail closed | A lost claim stops the stage, the copy, the swap, the drop and the cleanup. | `testWorkerStaleHolder`, `TestStepCleanupChecksTheClaimBeforeTheDeletes`, `TestCopyCheckedKeyStopsWhenTheClaimIsStale`, `testRestoreAreaSwapFenced` |
| fail closed | A failure record persists before cleanup, and a replacement worker cannot mark the restore succeeded. | `restore_worker_end_cases.go` cases `a takeover after ...` on both stores |
| boundary check | An explicit leave needs the maintenance right and a restore ID of the valid format. | `TestLeaveMaintenanceNeedsTheUncheckedRestore` |
| authorize at point of use | The store compares the exact failed restore ID in the transaction of the leave. | `restore_unchecked_cases.go` cases on both stores |
| encode or contain | The maintenance answer uses a fixed message and holds no part of the stored error; probes hold no restore details. | `TestMaintenanceHidesTheUncheckedRestore`, `checkBareAnswersHide` |
| audit | The accepted override writes an audit entry with the person, restore, code and acknowledged risk. | `testLeaveUnchecked`, `TestLeaveMaintenanceNeedsTheUncheckedRestore` |

The first draft also said: "Each step rechecks authorization at point of use in its transaction". Only the swap makes the restored data live, so only the swap needs this check. Main does not have it yet. Task 5.1 adds it (decision 4).

A holder that lost its claim gets `durable.ErrClaimLost`. This refusal writes a log line and no audit entry, because it is a normal result of a takeover and not a refused person.

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| copy | The holder dies. | Another worker claims the restore after the lease ends and runs the copy again. |
| swap | The holder dies before the commit. | The transaction rolls back, or it did not start yet. Another worker swaps. |
| swap | The holder dies after the commit. | The step is recorded. Another worker continues with the next step. |
| cleanup | A session holds a lock on the old data. | The cleanup tries again. After 10 waits the restore ends failed and the restored data stays live. |
| the end of a restore that failed after its swap | The holder dies before the row ends. | The failure record persists before cleanup. Another worker ends the restore `failed`; it cannot end it `succeeded` (#5912 fixed). |
| a swap or checks that fail after the swap | The live data did not pass its checks. | The restore ends `failed` and the data stays live. Maintenance mode stays until another restore passes its checks or an authorized explicit leave with the exact restore ID and acknowledged risk. The failed state and warning stay. |
| any step before the swap | A cancel lands. | The next fenced write is refused. The row ends failed. |

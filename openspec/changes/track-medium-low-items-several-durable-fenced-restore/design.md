## Context

A restore must survive the death of the worker that holds it, and a worker that lost its claim must change nothing.

## Decisions

1. **The claim is checked at each write.** The swap checks the claim in its own transaction. On PostgreSQL the drops of the areas do too. Four writes have no such transaction: the copy into a staging area, the write of a live blob, the delete of a temporary blob key, and, on SQLite, the removal of the file of an area. The first three call `CheckRestoreFence` just before they write. The removal on SQLite runs after a transaction that checks the claim, and the record of the step after it checks the claim again. This check cannot close the time between the check and the write, so the design does not rely on it alone. An area carries the claim token in its name, the record of the stage step is fenced, a live blob is never overwritten, and a temporary key carries the claim token.
2. **A row that ended does not stop the cleanup.** `CheckRestoreFence` checks the claim first and the row second. So `ErrRestoreNotRunning` comes only for a live claim. The cleanup continues on it, because a cleanup after the end of the row must still remove what the restore left. The stage step ends on it.
3. **No answer for a background wait.** The restore row holds the reason and the count of the waits of the cleanup. No request answers 503 for such a wait.

4. **The swap will check for a revoked right (lead, 2026-12-22).** Main does not do this yet: task 5.1 adds it. The right `server:restore` is checked at the start and at the cancel. The right `server:restore-access` is read one time, at the start, and the operation stores the result. The swap replaces each access table on the strength of that stored result. So the swap will check both rights again, in its own transaction, before it changes data. It will refuse when the right was revoked: an administrator who removes a compromised person expects that the restore of that person ends. It will not refuse when the right only expired: an expired temporary administrator must not break a restore in a disaster. An error of the check will stop the restore before the swap.
5. **The revoke of an access token does not stop a restore.** The right belongs to the principal, not to the token. Task 5.2 will put the ID of the token that started the restore on the restore row and in the audit entry, so a person who revokes a stolen token can find the restore and cancel it. The guide will say so. Main has neither yet.

## Layers (defense in depth)

| Layer | Guard | Test |
| --- | --- | --- |
| boundary check | The handler checks the right and the presence of a worker before the insert. | `TestRestoreStartRefusedAfterRightRevoked`, `TestStartRestoreNeedsAWorker` |
| encode or contain | The store makes the area name from a checked restore ID and token. | `testRestoreStagingNameHostileInputRefused` on both stores |
| limit | The cleanup waits 5 s in one try and 10 times in all. | `TestDropOldLiveSchemaStopsAtDeferralLimit` |
| authorize at point of use | Start and cancel check the right at each request. | `TestRestoreStartRefusedAfterRightRevoked`, `TestRestoreCancelRefusedAfterRightRevoked` |
| fail closed | A lost claim stops the stage, the copy, the swap, the drop and the cleanup. | `testWorkerStaleHolder`, `TestStepCleanupChecksTheClaimBeforeTheDeletes`, `TestCopyCheckedKeyStopsWhenTheClaimIsStale`, `testRestoreAreaSwapFenced` |

The first draft also said: "Each step rechecks authorization at point of use in its transaction". Only the swap makes the restored data live, so only the swap needs this check. Main does not have it yet. Task 5.1 adds it (decision 4).

A holder that lost its claim gets `durable.ErrClaimLost`. This refusal writes a log line and no audit entry, because it is a normal result of a takeover and not a refused person.

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| copy | The holder dies. | Another worker claims the restore after the lease ends and runs the copy again. |
| swap | The holder dies before the commit. | The transaction rolls back, or it did not start yet. Another worker swaps. |
| swap | The holder dies after the commit. | The step is recorded. Another worker continues with the next step. |
| cleanup | A session holds a lock on the old data. | The cleanup tries again. After 10 waits the restore ends failed and the restored data stays live. |
| the end of a restore that failed after its swap | The holder dies before the row ends. | Another worker can end the restore `succeeded`. This is a known defect of main (#5912). |
| any step before the swap | A cancel lands. | The next fenced write is refused. The row ends failed. |

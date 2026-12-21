## Context

A restore must survive the death of the worker that holds it, and a worker that lost its claim must change nothing.

## Decisions

1. **The claim is checked at each write.** The swap and each drop of an area check the claim in their own transaction. Three writes have no such transaction: the copy into a staging area, the write of a live blob, and the delete of a temporary blob key. Each of them calls `CheckRestoreFence` just before it writes. This check cannot close the time between the check and the write, so the design does not rely on it alone. An area carries the claim token in its name, the record of the stage step is fenced, a live blob is never overwritten, and a temporary key carries the claim token.
2. **A row that ended does not stop the cleanup.** `CheckRestoreFence` checks the claim first and the row second. So `ErrRestoreNotRunning` comes only for a live claim. The cleanup continues on it, because a cleanup after the end of the row must still remove what the restore left. The stage step ends on it.
3. **No answer for a background wait.** The restore row holds the reason and the count of the waits of the cleanup. No request answers 503 for such a wait.

## Layers (defense in depth)

| Layer | Guard | Test |
| --- | --- | --- |
| boundary check | The handler checks the right and the presence of a worker before the insert. | `TestRestoreStartRefusedAfterRightRevoked`, `TestStartRestoreNeedsAWorker` |
| encode or contain | The store makes the area name from a checked restore ID and token. | `testRestoreStagingNameHostileInputRefused` on both stores |
| limit | The cleanup waits 5 s in one try and 10 times in all. | `TestDropOldLiveSchemaStopsAtDeferralLimit` |
| authorize at point of use | Start and cancel check the right at each request. | `TestRestoreStartRefusedAfterRightRevoked`, `TestRestoreCancelRefusedAfterRightRevoked` |
| fail closed | A lost claim stops the stage, the copy, the swap, the drop and the cleanup. | `testWorkerStaleHolder`, `TestStepCleanupChecksTheClaimBeforeTheDeletes`, `TestCopyCheckedKeyStopsWhenTheClaimIsStale`, `testRestoreAreaSwapFenced` |

The first draft also said: "Each step rechecks authorization at point of use in its transaction". Main does not do this. A step checks the claim, not the right of the person who started the restore. The right `server:restore-access` is read one time, at the start, and the operation stores the result. Task 5.1 holds this open.

A holder that lost its claim gets `durable.ErrClaimLost`. This refusal writes a log line and no audit entry, because it is a normal result of a takeover and not a refused person.

## Failure modes

| Step | Failure | State after |
| --- | --- | --- |
| copy | The holder dies. | Another worker claims the restore after the lease ends and runs the copy again. |
| swap | The holder dies before the commit. | The transaction rolls back. Another worker swaps. |
| swap | The holder dies after the commit. | The step is recorded. Another worker continues with the next step. |
| cleanup | A session holds a lock on the old data. | The cleanup tries again. After 10 waits the restore ends failed and the restored data stays live. |
| any step before the swap | A cancel lands. | The next fenced write is refused. The row ends failed. |

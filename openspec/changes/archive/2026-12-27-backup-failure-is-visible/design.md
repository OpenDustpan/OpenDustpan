## Context

A backup ends in two places. `failRow` ends it after an error, under the fence of its claim. `FailEndedBackups` ends the row of an operation that stopped with no end write, for example after a cancel.

## Decisions

1. **One type for the failure.** `backup.Failure` has a cause and a text, and only `failureOf(err)` makes one. The row, the log line, the counter, the audit entry and the restore text take a `Failure` and never an `error`. The text of an operation that stopped is constant too: the last error of an operation can hold driver text. So no place can pass a driver error on.

2. **The causes.** `state-unreadable`, `blob-missing`, `blob-damaged`, `blob-store`, `data-removed`, `database`, `target`, `refused`, `stopped` and `other`. A new cause needs a line in the guide. A test compares the two lists.

3. **The text is an allowlist.** A known error type gives its own fields: the kind of the object, the namespace, the name, the ID, the blob key and the step. Names are quoted, so a control character cannot start a new line. An unknown error gives the step and the cause `other`. The log line gives the wrapping context of our own code, as the restore log does.

4. **The entry is in the transaction that ends the row.** `FinishBackup` and `FailEndedBackups` write it. So a failed row always has its entry, and a repeated end writes no second one.

5. **The counter follows the commit.** The process that ended the row counts it after the commit. A process that stops between the two loses one count. The audit entry and the gauge do not depend on it.

6. **The gauge reads the store.** `Registry.LastGoodBackup` answers the newest end time of a succeeded backup that no restore started. Two instances and a restarted one give the same value. A scrape shares one read for 2 seconds, like the blob purge gauges.

7. **The restore text.** Only the pre-backup step makes the error with "The live data did not change.", and only when its backup ended as failed. The step before `MarkRestoreApplying` writes only to the target and to the row of the restore.

## Structure

The bug class is "a failure whose cause nobody sees". `Failure` has no exported field. Its zero value means success. The store accepts a failed end only with a nonzero failure.

## Contract

- Text of a restore: `the restore stopped at its backup of the live data: <text of the backup>. The live data did not change.` The code of the restore is `restore.pre-backup-failed`.
- Alert rules in the guide: no good backup for 26 hours, or no series; and a rise of the failure counter.
- Audit entry: action `server:backup`, kind `change`, outcome `failure`, object `backup <id>`, reason `cause <cause>`.

## Risks

- A new installation has no backup. The first alert rule fires until its first backup. The guide says so.
- The gauge reads the rows. It does not check that the files are still in the target. `opendustpan backup check` does that.
- A store outside this repository must follow the changed `Registry` port.

## 1. Record

- [x] 1.1 `GLOSSARY.md`: change "Shred" and add "Shred target". Check: `make docs-lint`.
- [x] 1.2 The columns of the tries, the CHECK of the reasons and the partial index, in both baselines and in the backup tables. Check: `sqlc diff`, and `TestShredSchemaRefuses` writes each row that a CHECK must refuse. Task 4.2 adds `key_count` and `keys_sha256`, with the route that reads them.
- [ ] 1.3 SECURITY. The store reads the keys of a plan, a log version and a file set in the transaction of the redaction, and refuses a request with keys. Test: `RunRedactor`, "a caller names a blob", "the record names each blob" and "the record has the target `@live`", for each kind. Removal test: accept the keys of the caller, and it fails. Denial entry: covered by the service that calls the redaction.
- [x] 1.4 The methods of `historyshredsvc.Log`, first in the conformance suite, then in SQLite and PostgreSQL. Check: `RunRedactions` on both, with a stale fence, a target that is done, an unknown reason, the result of an old try, a requeue between the read of the record and `StartShred`, and an audit write that fails for each method. Two waits with the same reason at the same time write one entry. A lower `Erased` does not lower the stored value.
- [ ] 1.5 `ShredFacts` reads each table that names a blob, also the state versions, the checkpoints and the journal. Check: one row for each table in `RunRedactions`, a test that compares its tables with `blobRefs` of the backup, and a query plan test that finds an index for each table.

## 2. Erase

- [ ] 2.1 SECURITY. `blob.Eraser` with the suite `blobtest.RunEraser`, for the directory, the S3 and the cache adapter and the view of a namespace. Check: a key of another namespace gives `ErrOutOfScope` and no call; a store with no `Erase` under the view and under the cache gives `ErrEraseUnsupported`. Removal test: remove the check of the scope, and the row fails. Denial entry: the entry of the try. The suite runs with a fake S3 server that answers 204 and keeps the object, that answers with a delete marker, and that answers 403.
- [ ] 2.2 The real S3 servers of `make test-s3` run `RunEraser`, one time with a bucket that has versioning. Check: `ErrVersionsRemain` for that bucket, for the first and for the second `Erase` of a key.

## 3. Operation

- [ ] 3.1 The purpose `history-shred`, its role and the action `history:shred`. Check: `RunHousekeeping`, and a new namespace has the grant. Add the grant to `docs/reference/code-rules.md`. Before the merge, check that no version is tagged; otherwise add the migration that `design.md` names. Update `docs/explanation/housekeeping-principals.md` and `docs/guides/principals-and-groups.md`: 15 principals.
- [ ] 3.2 SECURITY. `condemned` and its four checks. Test: `TestCondemnedHostile`, one row for each check, with a state blob, a checkpoint and another log version of the same namespace, and a missing key record of an item that is not redacted. Removal test: remove each check, and its row fails. Denial entry test: the entry of the try has the reason `invalid-record` or `still-used`.
- [ ] 3.3 One try. Check: `TestShredStops` stops after each step and runs again; `TestShredKeyBlobFirst` fails when the content goes first; `TestShredTwoInstances`, also on PostgreSQL with two connections; `TestShredStillThere` with the S3 adapter and a server that answers 204 to a DELETE and keeps the object; `TestShredEachKeyVersion` with a second key blob after the redaction, also in a bucket with versions where the first try leaves a marker on it; `TestShredPlanWaitsForLateUpload`; `TestShredAfterPurge`; `TestShredFileSet`; a log with an unnamed chunk still ends `done`; a try that ends at its time limit continues from `erased_count`.
- [ ] 3.4 SECURITY. The grant at each try. Test: `TestShredNotAllowed`: with a revoked grant, nothing is deleted and the pauses grow. Removal test: skip the check, and it fails. Denial entry test: the entry has the outcome denied.
- [ ] 3.5 SECURITY. One lease with its own holder for each blob, and no delete while a backup or a restore runs. Test: `TestShredHoldsOneLeasePerBlob` counts `LiveLeases` with 8 deletes at a time. `TestShredWaitsForBackup` and `TestShredWaitDoesNotGrow` check that a wait does not count and does not double the pause. Removal test: share one holder, and it fails. Denial entry: the entry of the try has `backup-running` or `restore-running`.
- [ ] 3.6 The audit entry comes before the delete and after it. Check: `TestShredEntryFails`: when the first entry cannot be stored, no blob goes; when the second cannot, the target stays pending.
- [ ] 3.7 The schedule `history.shred`, its limits and the metric. Check: a run with 1,001 due redactions, and a run that reaches its time. A table test of the pause covers each exception, and a try at its time limit with no progress doubles it.
- [ ] 3.8 SECURITY. The upload of a plan part ends after 30 minutes. Test: `TestPlanPartDeadline` with a body that hangs, for the recorder and for the handler. Removal test: remove the deadline, and it fails. Denial entry: the refusal of the upload has its entry like the other refusals of that route.

## 4. Surfaces

- [ ] 4.1 The try of the request, with 10 seconds, and the fields `redactionID` and `deletion`. Check: `TestRedactAnswersDeletion` with a store that hangs: the answer is 200 with `pending` and `unreachable`.
- [ ] 4.2 SECURITY. The route of the keys. Test: `TestRedactionKeysHostile`: another namespace, no `namespace:read-audit`, and a cursor and a limit that are not valid. Removal test: remove the check of the namespace, and it fails. Denial entry test: the 403 has its entry.
- [ ] 4.3 SECURITY. The read of the redaction record, for each kind of item. Test: `TestRedactionRecord` and `TestRedactionRecordHostile`. It covers a soft-deleted and a purged unit. Removal test: remove the check of `unit:read`, and it fails. Denial entry test: a caller with no `unit:read` has its entry.
- [ ] 4.4 The API description, the clients, `docs/reference/jobs-api.md` and a new page `docs/reference/redactions-api.md` with the effective value of each time. Check: `make clients-check`.
- [ ] 4.5 `docs/guides/jobs.md`: what the server deletes, each reason and its command, and that backups and old object versions stay. A file set keeps its manifest, with the names, sizes and hashes of its files. Check: `make docs-lint`.
- [ ] 4.6 An e2e step redacts the log of a real job and then finds neither the chunks nor the wrapped key in the blob directory. Check: `make e2e`.

## 5. Restore

- [ ] 5.1 A restore that copied blobs and ends without a swap requeues `@live` in the transaction that ends its row. Check: `TestRestoreWithoutSwapRequeues`, for `FinishRestore` and for `FailEndedRestores`: the target was done, the restore fails after the copy, and the next run deletes the blob again. When the requeue fails, the row does not end.
- [ ] 5.2 The restore carries each new column of `redactions` and `redaction_targets`. After the swap, `RequeueShreds` for `@live` in each namespace. The change that lands second, this one or #6092, does this task. Check: a real backup from before the redaction, for a log version and for a file set: after the restore, the item stays redacted and the blobs go again.

## 6. Check

- [ ] 6.1 `make check` passes with zero findings. Confirmed by: CI.

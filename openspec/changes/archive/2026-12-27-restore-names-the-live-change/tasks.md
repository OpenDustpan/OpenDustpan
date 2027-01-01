## 1. The live change

- [x] 1.1 SECURITY. Read the live jobs in the swap of both stores and both kinds of restore, and end a job whose change ran as `failed` with the mark. Check: the cases "a change that began after the backup" and "a commit that began after the backup" of `TestJobRestoreEnds` on both stores, `TestChangesNow`, `TestLiveChange`, `TestAfterRestoreOfALiveChange`.
- [x] 1.2 SECURITY. Accept no hostile live row and no hostile mark, and never stop the restore for one. Check: `TestLiveJobsOfHostileRows`, `TestRestoreMarkValidate`, `TestBodyKeepsTheMarkOfARestore`.
- [x] 1.3 Set the mark and the counts again in each try of the swap. Check: the case "a retry of the swap after a change" of `TestJobRestoreEnds` on both stores and both kinds of restore.
- [x] 1.4 SECURITY. Lock the workspace of a job whose change began on the live server, or whose live record does not decode. Check: `TestJobRestoreEnds` on both stores, `TestLockOfALiveChange`, `TestLiveJobChangeBegan`, `TestLockOfARestoreIsTakenByNobody`, `TestTheBeginOfAStepComesBeforeItsProcess`.
- [x] 1.5 Answer the live state and the step in the job document. Check: `TestJobDocumentNamesTheLiveChange`, the API description.

## 2. The force-unlock

- [x] 2.1 SECURITY. Write a denied entry when the service refuses a job on the lock of a restore, with the check of the handler bypassed. Check: `TestForceUnlockOfTheLockOfARestoreIsAudited` in each adapter, `TestRecordJobUnlockRefusal`.

## 3. User path

- [x] 3.1 Tell the operator what `restored.live` means in `docs/guides/backup-restore-upgrade.md` and `docs/reference/jobs-api.md`. Check: `make docs-lint`.

# Tasks

No task starts before the project owner accepts RFC 151 and its pull request (#6435) is on main.

## 1. The gap first

- [ ] 1.1 Write the failing test for an attempt that starts again after the swap, in the NEW file `pkg/store/storetest/unchecked_backup_cases.go`. A backup starts, its claim expires, a restore swaps, and a second holder runs the write step. Check: `TestBackupAttemptAfterTheSwapHasTheMark` fails on main on both stores, because the backup succeeds with data from after the swap and with no mark. The pull request shows the output. If the test shows that the second attempt cannot read the new data, stop and correct the proposal.

## 2. The mark

- [ ] 2.1 Add the column to the baseline of both stores, `ExportPortable`, `RecordBackupAttempt` and the reads of a row. Check: the test of 1.1 passes, and the store suite has a case for each scenario of the requirement "A backup of data that is not checked has a mark". Removal test: without the read in the snapshot, the test of 1.1 fails.
- [ ] 2.2 SECURITY. Write the mark to the manifest and check it in the reader, in `pkg/backup/service.go`. Check: `TestManifestRefusesAHostileMark` has a control character, a path, a text that is too long and another ID form. Removal test: the test fails without the check. Denial entry test: a restore of such a backup writes one denied entry.

## 3. The refusal

- [ ] 3.1 SECURITY. Refuse the start in the start transaction of both stores, also for `StartBackupClaimed`. Check: store suite, `a backup start is refused until the checks end`, with a read error that starts no backup. Removal test: without the check, the case fails on both stores. Denial entry test: `TestRefusedBackupStartIsAudited` in `internal/api/server` finds one denied entry with the restore and the code.
- [ ] 3.2 Add `backup.restore-unchecked` to `internal/errcode/catalog_backup.go`, and the fields of the contract to the routes. Check: `make clients-check` and a test of each answer.

## 4. The users of the mark

- [ ] 4.1 Add the flag, the wait and the exit codes to `internal/cli/client/backup.go`. Check: one test for each scenario of the requirement "The backup command can wait for a restore", and one that counts one start and no second denied entry for the polls. The CLI refuses an ID that is not valid: `TestBackupCommandNeverPrintsAHostileMark`.
- [ ] 4.2 Print the mark before a restore, in `internal/cli/client/restore.go`. Check: `TestRestorePrintsTheMarkOfTheBackup`.
- [ ] 4.3 Skip a marked backup in `internal/cli/client/doctor_remote.go`. Check: `TestDoctorSkipsAMarkedBackup`.
- [ ] 4.4 Set the flag in `deploy/helm/opendustpan/templates/cronjob-backup.yaml`, with the value and its schema. Check: `make chart-lint`, with a case where the value is not less than the time limit of the Job.

## 5. Documents and proof

- [ ] 5.1 Write the refusal, the mark, the flag and the exit codes in `docs/guides/backup-restore-upgrade.md`, `docs/guides/kubernetes.md` and `docs/guides/doctor.md`, and a release note. Check: `make docs-lint`, and the usability check of the user path.
- [ ] 5.2 Add the term **Marked backup** to `GLOSSARY.md`. Check: `make docs-lint` passes, and the term has its _Avoid_ line.
- [ ] 5.3 Add an e2e step with the real binary: a backup after a restore whose checks failed has the mark and exit code 4. Check: `make e2e`.
- [ ] 5.4 `make check` has zero findings. Confirmed by: CI.

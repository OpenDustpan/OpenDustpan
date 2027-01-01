# Tasks

Issue #5852 is closed before task 1.1 starts. Issue #5878 is closed.

## 1. The users of the list read pages

- [x] 1.1 Add `BlobPages`, `StageWant`, `WantOf` and `CompareBlobs` to the NEW file `pkg/backup/blob_pages.go`, and change `StagePortable` in `pkg/backup/portable_read.go`. Check: `TestCompareBlobs` has a missing key, an extra key, a key two times, another key, another size, another MD5 and another seal flag, each at the first, the middle and the last reference, in the rows and in the manifest. The references of the damaged blobs are in the same list.
- [x] 1.2 Use them in `internal/store/sqlite` and `internal/store/postgres`, and delete `checkStagedBlobs` and `checkStagedBlobRefs`. Check: `testPortableStageRefusesBlobs` of `storetest` runs on both stores with pages of one reference.
- [x] 1.3 Give the references of a restore and of `CheckRestore` as a `StageWant` in `pkg/backup/restore.go`. Check: the tests of `pkg/backup` pass with no change of an expected value, and `TestRoundTripsOfRestore` keeps its numbers.

## 2. Parts and limits

- [ ] 2.1 Add `backupLimits` and `ErrListTooLong` to the NEW file `pkg/backup/manifest_limits.go`. Check: `TestListTooLong` and `TestLargestPartFitsItsLimit`.
- [ ] 2.2 Add `encodePart` and `decodePart` to the NEW file `pkg/backup/list_parts.go`. Check: the hostile table of the design. A removal test for each guard: the size, the number of bytes read, the SHA-256, the number of entries, the sum of the bytes and its overflow, the order in a part, the order between two parts, the key form, the form of the bytes. The denial entry test of each guard is task 3.3a, because no server path uses the parts before part 3.
- [ ] 2.3 Add `checkLists` and the type `checkedLists` to the NEW file `pkg/backup/list_check.go`, with the rules between the lists. Check: `TestCheckListsRefusesHostileLists` has the rules between the lists, and `TestListNumbersRefuseBeforeARead` and `TestPartEntriesAreChecked` have the hostile table for each of the three lists. A removal test for each rule between the lists.
- [ ] 2.4 Fuzz `decodePart`. Check: `FuzzDecodePart` finds no panic, and the entries of each accepted part encode and decode to the same entries.
- [ ] 2.5 Add the term **List part** to `GLOSSARY.md`. Check: `make docs-lint`.

## 3. Format 4

- [ ] 3.1 Write and read format 4 in `pkg/backup/service.go`. Check: `TestBackupOfAnInstallationWithManyBlobs` (450,000 blobs) fails on main and passes, and the pull request gives its peak memory. `TestBackupWithATooLongListCopiesNothing` uses a small limit. `TestCollectorStopsAtTheLimit` proves that the list never holds more than the limit.
- [ ] 3.1a Read one part at a time in `Check`, `verifyTargetBlobs`, `refuseKeys`, `copyBlobs`, `checkNamedBlobs`, `damagedOnce` and `findingsOf`. This is here and not in part 1, because a manifest of format 3 can hold its keys in any order, and the merge of the lists needs the order. Check: the hostile table of the design for two parts, and `TestRoundTripsOfRestore`.
- [ ] 3.2 Compute the SHA-256 of each blob in the copy, and compare it in the check, in the copy of a restore and in its end step, before the write to the live key. Removal and denial entry test: bytes with the same size and MD5 and another SHA-256. The test uses a pair of contents with one MD5 that is public. Check: `TestBlobWithTheSameMD5IsRefused` on both stores.
- [ ] 3.3 Refuse a changed part before the swap in `pkg/backup/restore_steps.go`. Removal and denial entry test: the restore fails with `backup.corrupt`, the audit log has one entry with the outcome `denied`, and the live data does not change. Check: `TestRestoreRefusesAChangedPart` on both stores.
- [ ] 3.3a Prove the denial entry of each guard of the parts: a restore of a backup that the guard refuses writes one audit entry with the outcome `denied`. Check: `TestRestoreOfABadPartIsAudited` on both stores, for each line of the hostile table.
- [ ] 3.3b Make the largest manifest that the limits allow, and read it. Check: `TestLargestManifestIsRead`.
- [ ] 3.4 Call `checkLists` in the end step of a backup, in `Check`, in `CheckRestore` and in the stage step. Check: `TestBadPartOfEachListStopsBeforeMaintenanceMode` runs for the three lists, with a full restore, a check-only restore and `CheckRestore`. `TestRestoreOfABackupWithADamagedRegistryFile` restores a backup that has a registry file in `damaged`.
- [ ] 3.5 Read all parts in the end step of a restore before its first write, and give the text for a restored database. Removal and denial entry test: `TestPartChangedAfterTheSwap` on both stores.
- [ ] 3.6 Pin the exact bytes of the manifest, and refuse an unknown member. Check: `TestPinCoversEachByteOfTheManifest` and `TestManifestRefusesAnUnknownMember`.
- [ ] 3.7 Write the audit entry with the SHA-256 in the stage step, and name the SHA-256 in the end and failure entries, for issue #5854. Check: `TestRestoreAuditNamesTheManifest` on both stores, for a success, a failure inside the stage step, a failure after the swap, a manifest that cannot be read, and a stage step that runs two times.
- [ ] 3.8 Refuse more than `MaxUnverifiedKeys` in the reader, and delete `recordUnverifiedOverLimit`. Check: `TestReaderRefusesTooManyUnverifiedKeys`.
- [ ] 3.9 Give numbers in the answers of `internal/api/server/backups.go` and `internal/api/server/restores.go`, and regenerate the API description. The description says that `blobCount` does not include the damaged blobs. `manifest` always holds the six numbers, with no `omitempty`, and the description lists them under `required`. Check: `TestGetBackupHasNoBlobList`, `make clients-check`, `TestManifestAnswerHoldsEachNumber` (reads the raw JSON of a backup and of a restore with no blob, and fails for each of the six names that is not there) and `TestBackupWithoutManifestHasNoManifestMember` (a running and a failed backup).
- [ ] 3.9a Remove `unverifiedKeyCount` from `internal/api/server/backups.go`, `internal/api/server/backups_test.go`, `internal/api/server/backup_unverified_test.go` and the sentence in `docs/guides/backup-restore-upgrade.md`, which names `manifest.unverifiedCount` instead. Regenerate `openapi.json` and the clients. Check: `rg unverifiedKeyCount` finds no line outside `openspec/`, and `make clients-check`.
- [ ] 3.10 Console #323 merges first. The console accepts the two forms of the answer, in its own repository, before this pull request merges. Check: the e2e run of the console on a server with each form.
- [ ] 3.11 Read the numbers in `internal/cli/client/backup.go` and `internal/cli/client/restore.go`. Check: the output tests keep their text.
- [ ] 3.12 Add the parts to the model in `internal/servertest/roundtrips_test.go`. Check: `TestRoundTripsOfBackup` and `TestRoundTripsOfRestore`.
- [ ] 3.13 Update "Layout of a backup" in, and add the limit of 10 million blobs with its error, its command and the memory near it to, `docs/guides/backup-restore-upgrade.md`. Check: `make docs-lint`.
- [ ] 3.14 Add `warnFrom` and `nearLimits` to `pkg/backup/manifest_limits.go`, and give the warnings in the API, the CLI and the log. Check: `TestNearLimits` runs for each list of the table one below the warning, at the warning, at the limit and one above it. `TestBackupWarnsNearALimit` uses a small limit and reads the API answer, the CLI output and the one log line.
- [ ] 3.15 Add the two gauges to `internal/metrics` and to `docs/guides/observe.md`. Check: `TestBackupListGauges` reads the two values for each list, and refuses a list name that is not in the table.
- [ ] 3.16 Say in `docs/guides/backup-restore-upgrade.md` what a person can do at the warning: delete and purge the stacks and workspaces that nobody needs, set a shorter `--plan-retention` or `--job-log-retention`, give the server more memory, or move units to a second installation. Check: `make docs-lint` and a usability check of each step.
- [ ] 3.17 Add an e2e step that changes one byte of a part, runs `opendustpan backup check`, and gets the refusal. Check: `make e2e`.

## 4. Finish

- [ ] 4.1 Usability check from the docs page alone. `make check` has zero findings. Archive the change.

# Tasks

## 1. The users of the list read pages

- [ ] 1.1 Add `BlobPages`, `StageWant` and `CompareBlobs` to the NEW file `pkg/backup/blob_pages.go`, and change `StagePortable` in `pkg/backup/portable_read.go`. Check: `TestCompareBlobs` has a missing key, an extra key, another size, another MD5 and another seal flag.
- [ ] 1.2 Use them in `internal/store/sqlite` and `internal/store/postgres`, and delete `checkStagedBlobs` and `checkStagedBlobRefs`. Check: the cases of `storetest` for the staged blobs pass on both stores, with a new case of two pages.
- [ ] 1.3 Read pages in `pkg/backup/restore_steps.go`, `pkg/backup/staging.go`, `pkg/backup/damaged.go` and `pkg/backup/service.go`. Check: the tests of `pkg/backup` pass with no change of an expected value, and `TestRoundTripsOfRestore` keeps its numbers.

## 2. Parts and limits

- [ ] 2.1 Add `backupLimits` and `ErrListTooLong` to the NEW file `pkg/backup/manifest_limits.go`. Check: `TestLargestManifestIsRead` makes the largest manifest that the limits allow.
- [ ] 2.2 Add `encodePart` and `decodePart` to the NEW file `pkg/backup/list_parts.go`. Check: the hostile table of the design. A removal test for each guard: the size, the number of bytes read, the SHA-256, the number of entries, the order in a part, the order between two parts, the key form, the unknown member.
- [ ] 2.3 Fuzz `decodePart`. Check: `FuzzDecodePart` finds no panic, and the entries of each accepted part encode and decode to the same entries.
- [ ] 2.4 Add the term **List part** to `GLOSSARY.md`. Check: `make docs-lint`.

## 3. Format 4

- [ ] 3.1 Write and read format 4 in `pkg/backup/service.go`. Check: `TestBackupOfAnInstallationWithManyBlobs` (450,000 blobs) fails on main and passes. `TestBackupWithATooLongListCopiesNothing` uses a small limit.
- [ ] 3.2 Refuse a changed part before the swap in `pkg/backup/restore_steps.go`. Removal and denial entry test: the restore fails with `backup.corrupt`, the audit log has the failed restore, and the live data does not change. Check: `TestRestoreRefusesAChangedPart` on both stores.
- [ ] 3.3 Pin the exact bytes of the manifest, and refuse an unknown member. Check: `TestPinCoversEachByteOfTheManifest` and `TestManifestRefusesAnUnknownMember`.
- [ ] 3.4 Refuse more than `MaxUnverifiedKeys` in the reader, and delete `recordUnverifiedOverLimit`. Check: `TestReaderRefusesTooManyUnverifiedKeys`.
- [ ] 3.5 Give numbers in the answers of `internal/api/server/backups.go` and `internal/api/server/restores.go`, and regenerate the API description. Check: `TestGetBackupHasNoBlobList` and `make clients-check`.
- [ ] 3.6 Read the numbers in `internal/cli/client/backup.go` and `internal/cli/client/restore.go`. Check: the output tests keep their text.
- [ ] 3.7 Add the parts to the model in `internal/servertest/roundtrips_test.go`. Check: `TestRoundTripsOfBackup` and `TestRoundTripsOfRestore`.
- [ ] 3.8 Update "Layout of a backup" and the limits in `docs/guides/backup-restore-upgrade.md`. Check: `make docs-lint`.
- [ ] 3.9 Add an e2e step that changes one byte of a part, runs `opendustpan backup check`, and gets the refusal. Check: `make e2e`.

## 4. Finish

- [ ] 4.1 Usability check from the docs page alone. `make check` has zero findings. Archive the change.

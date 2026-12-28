## 1. Rule

- [x] 1.1 `ItemKeyBlobGracePeriod` is 24 hours, with its comments. Check: `TestItemKeyBlobsGarbageWaitsForTheCommit` keeps a blob of 23 hours and returns one of 24 hours. It fails on main.
- [x] 1.2 SECURITY. The port `secret.ItemKeyBlobRecords`, with its conformance suite in `pkg/secret/secrettest`, in SQLite and PostgreSQL. Test: `RunItemKeyBlobRecords`, with a committed record, a rolled back record, a shredded record, another attempt of the same key, a blob of another namespace, an unknown namespace and a page that is too large. Removal test: drop the check of the namespace, and its row fails. Denial entry: none, the port has no caller from outside; the entry of the run covers it.
- [x] 1.3 SECURITY. `Garbage` reads page by page and refuses an answer that names a blob it did not ask about. Test: `TestItemKeyBlobsGarbageHostileRecords`. Removal test: drop the check, and it fails. Denial entry: none, the run counts the namespace as failed.

## 2. Cleanup

- [x] 2.1 The purpose `item-key-cleanup`, its role and the action `namespace:clean-up-item-keys`, in the code and in both baselines. Check: `TestHousekeepingRoles`, and a new namespace has the grant.
- [x] 2.2 SECURITY. The authorization of each namespace. Test: `TestCleanupDenied`. Removal test: skip the check, and it fails. Denial entry test: the entry has the outcome denied and names the cause, also when the authorizer fails.
- [x] 2.3 SECURITY. The lease, and the second read of the names under it. Test: `TestCleanupHeld` with a backup and a restore, `TestCleanupReadsNamesUnderLease`, and `TestCleanupStopsWithItsLease` for a slow batch. Removal test: drop the lease or the second read, and its test fails. Denial entry: none, a wait is not a denial; the result has `held`.
- [x] 2.4 SECURITY. The entry before the first delete, under the fence. Test: `TestCleanupEntryFails`, with a store that is down and with a stale fence: nothing is deleted. Removal test: ignore the error of the entry, and it fails. Denial entry: none, the store refused the entry itself.
- [x] 2.4b SECURITY. The primary installation, before the listing and in each batch. Test: `TestCleanupNotHome` and `TestCleanupMovesBetweenBatches`. Removal test: drop either check, and its test fails. Denial entry: none, this installation writes nothing in the namespace; the result has `notHome`.
- [x] 2.4c SECURITY. The age counts from the clock of the database, and a clock that differs too much ends the run in the namespace. Test: `TestCleanupDatabaseClock`. Removal test: pass the clock of the server to the rule, and the test fails. Denial entry: none, a log line has `clock_skew`.
- [x] 2.5 The limits: a batch, a run, and one failed namespace that does not stop the others. Check: `TestCleanupLimits` and `TestCleanupGoesOn`.

## 3. Server

- [x] 3.1 The schedule `secret.item-key-cleanup`, its runner kind and its log line. Check: `TestItemKeyCleanupOfTheServer` on both stores with a directory of blobs.
- [x] 3.2 The read-only setting `itemKeys.orphanGrace`. Check: `TestItemKeyOrphanGraceSetting`: the value is the constant, and a `PATCH` answers 409.
- [x] 3.3 `docs/guides/s3-blobs.md`, `docs/reference/settings-api.md`, `docs/explanation/housekeeping-principals.md`, `docs/guides/principals-and-groups.md` and `docs/reference/namespaces-api.md`. Check: `make docs-lint`.
- [x] 3.4 `GLOSSARY.md`: "Orphan cleanup" names the schedule. Check: `make docs-lint`.
- [x] 3.5 The comments that name a cleanup are correct. Check: `rg -n 'orphan cleanup|a cleanup' pkg/secret pkg/job` shows no sentence that is false.
- [x] 3.6 A note in the tasks of `key-encryption-key-rotation` about the old blob of a rewrap.

## 4. Check

- [ ] 4.1 `make check` passes with zero findings. Confirmed by: CI.

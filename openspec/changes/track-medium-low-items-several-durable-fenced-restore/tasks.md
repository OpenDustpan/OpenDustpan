## 0. Confirm against the code first

- [x] 0.1 Compare each fact of the first draft with main. Check: the proposal lists each difference.

## 1. Tests

- [x] 1.1 Prove that a stale holder stages nothing and deletes no temporary key of another holder, on SQLite and PostgreSQL. Check: `TestRestoreConformance`, the stale holder case of each step, fails without the two guards.
- [x] 1.2 Prove each guard at its own step. Check: `TestStepCleanupChecksTheClaimBeforeTheDeletes` and `TestCheckStageClaimMapsTheRefusal`.
- [x] 1.3 Prove the lock wait of the cleanup and its limit. Check: `TestDropOldLiveSchemaRetriesOnHeldLock` and `TestDropOldLiveSchemaStopsAtDeferralLimit`, on main.
- [x] 1.4 Prove the 409 answer of a second start and the 403 answer of a start. Check: `TestSecondRestoreStartNamesTheRunningRestoreAndIsAudited`, on main, and `TestRestoreStartRefusedAfterRightRevoked`.
- [x] 1.5 SECURITY. Send hostile names and tokens straight to the staging port on SQLite and PostgreSQL. Check: `TestRestoreConformance/staging_refuses_invalid_restore_names_before_loading_data`, on main.
- [x] 1.6 SECURITY. Revoke the right during a restore and cancel it. Check: `TestRestoreCancelRefusedAfterRightRevoked` gets 403 `access.denied`, an unchanged restore and one denied audit entry.
- [x] 1.7 SECURITY. Prove three fences of main that had no failing test: the check of the swap under the write lock on SQLite, the check before the drops of the areas, and the fence of the report of the check step. Check: `TestRestoreSwapRefusesAChangeDuringTheSwap` on SQLite, and `TestRestoreConformance`, the cases `cleanup drops the areas of its restore and of ended restores` and `a stale, canceled or foreign fence cannot write a restore row`, fail without them.

## 2. Work

- [x] 2.1 Check the claim before the stage and before the delete of temporary keys. Check: `go test -race ./pkg/backup`.
- [x] 2.2 Kill the holder during the copy and while the swap waits for its lock, with 2 workers on one PostgreSQL database. Check: `TestRestoreTakeoverAfterKillInCopy` and `TestRestoreTakeoverAfterKillWhileSwapWaits` in `internal/servertest`.

## 3. Side effects

- [x] 3.1 Set the round-trip count of a restore. Each of the 2 new checks makes 7 round trips, so a restore makes 14 more, with any count of units. No request of a client changes. Check: `TestRoundTripsOfBackup` and `TestRoundTripsOfRestoreWithSwapConflict` with the terms `stageClaimCheckTrips` and `cleanupClaimCheckTrips`.
- [x] 3.2 The swap adds the `data_unchecked` column to the `restores` baseline of each dialect, the restore error code `restore.data-unchecked` and the maintenance codes `maintenance.restore-unchecked` and `maintenance.no-unchecked-restore` to the catalog, and ADR 471. Check: `make generate`, `sqlc diff`, `TestRestoreErrorCodesAreInTheCatalog`, `TestUncheckedRestoreIsInsideTheLimits` and `docs/adr/0471-a-restore-that-failed-after-its-swap-keeps-maintenance-mode.md`.

## 4. Definition of done

- [x] 4.1 The routes, their authorization actions and the worker check are on main. Check: `internal/api/server/restores_test.go` and `internal/api/server/worker_test.go`.
- [x] 4.2 The e2e suite kills the holder during a restore and another instance ends the restore. Check: `haRestoreWithKill` in `e2e/ha_restore_test.go`, on main since #5591. It kills the holder during the stage step, and both CLIs read the restored state. Task 2.2 covers a kill during the copy and while the swap waits.
- [x] 4.3 The guides describe the behavior. Check: `docs/guides/several-instances.md` and `docs/guides/backup-restore-upgrade.md`, on main.
- [ ] 4.4 `make check` has zero findings. Confirmed by: CI.

## 5. Revoked right at the swap

- [ ] 5.1 SECURITY. Check in the swap transaction, on SQLite and PostgreSQL, that `server:restore` of the person who started the restore was not revoked, and also `server:restore-access` when the restore replaces the access tables because that person held it. An expired right does not stop the swap. Its own pull request, after this one. Check: a table with each way to lose the right (grant revoked, membership removed, group deleted, role changed, principal disabled, deleted, and made again with the same subject), an expired right, an error of the check, a denied audit entry, and a run without the guard that fails.
- [ ] 5.2 Name the ID of the access token that started the restore on the restore row, in the audit entry, in the API and in the CLI. The guide on a stolen token says to look for a running restore and to cancel it. In the pull request of task 5.1. Check: a test of the API and of the CLI, and no value of a token in the answer.

## 6. Failure after the swap

- [x] 6.1 Record a failure after the swap before the end of the restore, and end the restore failed after a takeover. Check: the takeover cases of `pkg/store/storetest/restore_worker_end_cases.go` in `TestRestoreConformance`, on SQLite and PostgreSQL.
- [x] 6.2 Keep maintenance mode while the live data is unchecked, and write the audit entry of the leave. Check: the cases of `pkg/store/storetest/restore_unchecked_cases.go` in `TestRestoreConformance`, on SQLite and PostgreSQL.
- [x] 6.3 SECURITY. Name the unchecked restore in the maintenance answer with no part of the stored error. Check: `TestMaintenanceNamesTheUncheckedRestore`, `TestMaintenanceHidesTheUncheckedRestore` and `TestLeaveMaintenanceNeedsTheUncheckedRestore`.
- [x] 6.4 The e2e suite reads the unchecked restore and leaves the mode. Check: `TestMaintenance` in `e2e/e2e_test.go`.
- [x] 6.5 SECURITY. Refuse a leave that does not name the unchecked restore. Compare the ID in the transaction of the leave. Check: the leave cases of `pkg/store/storetest/restore_unchecked_cases.go` on SQLite and PostgreSQL, and `TestLeaveMaintenanceNeedsTheUncheckedRestore` in `internal/api/server`.
- [x] 6.6 Keep the mode when a change of the audit chain ends. Check: `TestAuditChainKeepsTheModeOfAnUncheckedRestore` in `pkg/dustpan`.
- [x] 6.7 SECURITY. Mark the data as not checked in the swap transaction, and clear the mark with the record of the checks that passed. Refuse each leave between them. Check: `pkg/store/storetest/restore_window_cases.go` in `TestRestoreConformance`, on SQLite and PostgreSQL.
- [x] 6.8 SECURITY. End only the rows of the operations that the server read as ended. Check: the case `an operation that ends after the read of the operations keeps maintenance mode`, on SQLite and PostgreSQL.
- [x] 6.9 Keep the failed status and visible warning after the controlled override, and record the acknowledged risk in the audit entry. Check: the case `an operator leaves the maintenance mode of an unchecked restore with an audit entry` in `pkg/store/storetest/restore_unchecked_cases.go` on SQLite and PostgreSQL, and `TestLeaveMaintenanceNeedsTheUncheckedRestore` in `internal/api/server`.
- [x] 6.10 SECURITY. Health probes disclose no restore details. Check: `checkBareAnswersHide` in `e2e/maintenance_unchecked_test.go` for `/health/live` and `/health/ready`.

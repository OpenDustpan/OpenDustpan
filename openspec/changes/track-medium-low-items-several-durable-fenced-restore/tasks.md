## 0. Confirm against the code first

- [x] 0.1 Compare each fact of the first draft with main. Check: the proposal lists each difference.

## 1. Tests

- [x] 1.1 Prove that a stale holder stages nothing and deletes no temporary key of another holder, on SQLite and PostgreSQL. Check: `TestRestoreConformance`, the stale holder case of each step, fails without the two guards.
- [x] 1.2 Prove each guard at its own step. Check: `TestStepCleanupChecksTheClaimBeforeTheDeletes` and `TestCheckStageClaimMapsTheRefusal`.
- [x] 1.3 Prove the lock wait of the cleanup and its limit. Check: `TestDropOldLiveSchemaRetriesOnHeldLock` and `TestDropOldLiveSchemaStopsAtDeferralLimit`, on main.
- [x] 1.4 Prove the 409 answer of a second start and the 403 answer of a start. Check: `TestSecondRestoreStartNamesTheRunningRestoreAndIsAudited`, on main, and `TestRestoreStartRefusedAfterRightRevoked`.
- [x] 1.5 SECURITY. Send hostile names and tokens straight to the staging port on SQLite and PostgreSQL. Check: `TestRestoreConformance/staging_refuses_invalid_restore_names_before_loading_data`, on main.
- [x] 1.6 SECURITY. Revoke the right during a restore and cancel it. Check: `TestRestoreCancelRefusedAfterRightRevoked` gets 403 `access.denied`, an unchanged restore and one denied audit entry.

## 2. Work

- [x] 2.1 Check the claim before the stage and before the delete of temporary keys. Check: `go test -race ./pkg/backup`.
- [x] 2.2 Kill the holder during the copy and during the swap with 2 workers on one PostgreSQL database. Check: `TestRestoreTakeoverAfterKillInCopy` and `TestRestoreTakeoverAfterKillInSwap` in `internal/servertest`.

## 3. Side effects

- [x] 3.1 Not applicable: no request flow changes. The two checks run in the worker, so the round-trip budgets stay.
- [x] 3.2 Not applicable: this change adds no ADR, no schema change and no error code.

## 4. Definition of done

- [x] 4.1 The routes, their authorization actions and the worker check are on main. Check: `internal/api/server/restores_test.go` and `internal/api/server/worker_test.go`.
- [ ] 4.2 The e2e suite kills the holder during a restore and another instance ends the restore. The high availability test covers this task: `haRestartDuringRestore` in `e2e/ha_restore_test.go` restarts a server during a restore on main, and separate work extends it to kill the holder and to read the state with both CLIs. This change does not edit that test. Archive this change only when the extended test is on main.
- [x] 4.3 The guides describe the behavior. Check: `docs/guides/several-instances.md` and `docs/guides/backup-restore-upgrade.md`, on main.
- [ ] 4.4 `make check` has zero findings. Confirmed by: CI.

## 5. Decision

- [ ] 5.1 The project owner decides if the swap checks again that the person who started the restore still holds `server:restore` and `server:restore-access`. The first draft asked for a check in each step. Main checks at the start and at the cancel only. Build the check with a test that revokes the right between the start and the swap, or record the decision that the check at the start is enough.

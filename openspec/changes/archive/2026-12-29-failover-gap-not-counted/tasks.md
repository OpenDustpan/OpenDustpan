## 1. Failing tests first

- [x] 1.1 Add the gap cases to the conformance suite in `pkg/durable/durabletest/gaps.go`, with a rule of `pkg/durable/durabletest/mem.go` that breaks each one. Check: `go test ./pkg/durable/durabletest/` passes, and each broken rule makes its case fail.
- [x] 1.2 Add TestUnavailableStepIsDeferred and TestClaimLoopBacksOffDuringOutage in `pkg/durable`. Check: the rows of `ErrUnreachable` of the first test fail on main.

## 2. Durable operations

- [x] 2.1 Defer `namespace.ErrUnreachable` in every runner (`pkg/durable/runner.go`). Removal test: TestUnavailableStepIsDeferred. Denial entry: none, a deferral refuses no caller. Check: `go test ./pkg/durable/ -run TestUnavailableStepIsDeferred`.
- [x] 2.2 Keep a backup, a restore and a store check running when a step cannot reach the database (`pkg/backup/service.go`, `pkg/backup/restore_steps.go`, `internal/storecheck/steps.go`). Check: one test for each, named in the pull request.
- [x] 2.3 Add `durable_expiries` and the heartbeat condition to the claim, and `RecheckExpiries`, in both stores. Check: TestExpiryInGapDoesNotCount in `internal/store/postgres` and `internal/store/sqlite`, and the conformance suite in both.
- [x] 2.4 Check the expiries again before `ErrExpiryLimit` ends an operation (`pkg/durable/runner.go`). Removal test: TestExpiryLimitChecksExpiriesAgain. Check: the same test.
- [x] 2.5 Leave the rows of `durable_expiries` out of a restored store (`pkg/backup/coverage.go` and the column lists of both stores). Check: the coverage tests of both stores.

## 3. One owner

- [x] 3.1 Set one random instance ID in the default settings of `NewServer` (`pkg/dustpan/dustpan.go`), and remove the two fallbacks. Check: TestOneOwnerForEachProcess.

## 4. The sweep lock

- [x] 4.1 Return a check from `TryLockSweep`, and run it before each batch (`pkg/inventory/sweep.go`, `internal/store/postgres/sweep_lock.go`, `internal/store/sqlite/sweep_lock.go`). Removal test: TestSweepStopsWhenLockConnectionDies. Check: the same test, and TestSweepChecksItsLockBeforeEachBatch.
- [x] 4.2 Prove that two sweeps at once are safe. Check: TestTwoSweepsAtOnce.

## 5. Backoff

- [x] 5.1 Back off with jitter after a failed heartbeat (`pkg/dustpan/workerwatch.go`), and add jitter to the shipping (`pkg/audit/ship.go`). Check: one test for each loop bounds the store calls in a gap of 60 seconds.

## 6. Docs

- [x] 6.1 Describe the gap rules in `docs/guides/several-instances.md` and `docs/reference/code-rules.md`. Check: `make docs-lint`.

## 7. Findings of the review

- [x] 7.1 Store the failed end of a restore and its audit entries in one transaction (`pkg/backup/restore_steps.go`, both stores), and record `durable.StepFailed` for a failed backup and restore. Removal tests: TestRestoreWaitsOutADatabaseGap, TestRestoreFailureWhoseAnswerIsLost, TestBackupFailureWhoseAnswerIsLost, TestRunnerEndsARecordedFailure. Check: the same tests, and TestRestoreConformance in both stores.
- [x] 7.2 Count a full server and a full pool (`internal/store/postgres/unavailable.go`). Removal tests: TestFullServerIsNoGap, TestWaitForAPoolSlotIsNoGap, TestSilentConnectionOfAFullPoolIsAGap. Check: the same tests.
- [x] 7.3 Report a gap from a long transaction and from the maintenance reads of a restore (`internal/store/postgres/long_path.go`, `restore_operation.go`, `restore_minimum.go`). Removal tests: TestLongTransactionInAGap, TestMaintenanceReadsKeepTheGap, TestBinaryMinimumKeepsTheGap. Check: the same tests, and TestExportInAGap.
- [x] 7.4 Give the statements on the sweep lock connection the statement deadline (`internal/store/postgres/sweep_lock.go`). Removal test: TestSweepLockCheckEndsOnASilentConnection. Check: the same test.
- [x] 7.5 Add the conformance cases of a second check after an earlier heartbeat and of a heartbeat at the time of the expiry. Check: `go test ./pkg/durable/durabletest/`, and the conformance suites of both stores.

## 8. The limit of a stuck step

- [x] 8.1 Count the expiries of a living holder in both stores, with `FailStuck` and its audit entry. Check: the conformance cases for 19, 20, a completed step in between and a stopped holder in `pkg/durable/durabletest/living.go`, with a rule of `mem.go` that breaks each count.
- [x] 8.2 End a backup, a restore and a store check at the limit (`EndStuck`). Removal tests: TestStuckBackupEndsFailed, TestStuckCheckEndsFailed, and the two stuck cases of TestRestoreConformance. Check: the same tests.
- [x] 8.3 Show `livingExpiryCount` in the two backup answers and in the CLI. Check: the status cases of TestBackupConformance and `go test ./internal/api/server ./internal/cli/client`.
- [x] 8.4 Write the limit into ADR 298 decision 11 and `docs/reference/code-rules.md`. Check: `make docs-lint`.

## 9. Findings of the second review

- [x] 9.1 Keep the code that ended a session, and bound each write of the export (`internal/store/postgres/session_end.go`, `long_path.go`, `pkg/backup/service.go`). Removal tests: TestLongTransactionInAGap, TestBackupWithAStalledTargetEnds. Check: the same tests.
- [x] 9.2 Keep the count from the record of `StepFailed` on, in both stores. Removal test: the conformance case "the record of a failure keeps the living expiries". Check: the conformance suites, and TestStuckBackupShowsItsCount.
- [x] 9.3 Name the live data at the end of a restore that stopped after its swap (`StoppedRestoreEnd`, `restore.data-live`), and put the step into the end entry. Removal tests: the cases of TestRestoreConformance for ended operations and for a step that does not end. Check: the same tests, and `go test ./internal/cli/client -run Restore`.
- [x] 9.4 Write a slow end again as a counted failure (`pkg/backup/restore_steps.go`). Removal test: TestFailedRestoreRetriesASlowEndWrite. Check: the same test.
- [x] 9.5 Correct the texts to what the limit covers, and describe a step that never returns in `docs/guides/several-instances.md`. Check: `make docs-lint`.

## 10. Definition of done

- [x] 10.1 Implement step 9 of ADR 298 decision 12 in `e2e/ha_failover_test.go`. Step 9c now runs in TestHASilentDatabase with three instances and a PostgreSQL proxy that holds traffic in both directions. Each instance must refuse four writes with 503 within 32 seconds per request, turn unready and recover on resume. TestHAPostgresPair now checks synchronous replay, promotion and refusal of writes by the stale primary. Step 9b runs in TestHAPostgresPair/stale_primary. One of three instances reaches the old primary. It refuses a write with 503 and reports store-read-only while a peer accepts a write. It recovers within one health check period without a restart. Step 9a runs in TestHAPostgresPair/promotion. It promotes the standby during Pulumi and OpenTofu updates and a backup, measures the first write on each instance and checks that the backup records no failure or expiry. This case passed on Linux with PostgreSQL 18. The nightly HA job now sets `DUSTPAN_TEST_PG_BIN` for PostgreSQL 18. The pair test passed twice on Linux with PostgreSQL 18.6. On 2026-12-29, `make e2e-ha` passed on Linux at `1fbf9fe165` with PostgreSQL 18, three instances and a 500 MB backup. All three failover cases ran. The separate S3 takeover test needs MinIO and skipped in this run. Check: run `make e2e-ha` with that variable set and confirm that each failover case runs without a skip.
- [x] 10.2 `make check` with zero findings. The CI jobs for this target passed in run 52613823459 at `1fbf9fe165`. The separate e2e job failed on the job source log assertion.

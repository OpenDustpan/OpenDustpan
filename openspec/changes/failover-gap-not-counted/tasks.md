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

## 7. Definition of done

- [ ] 7.1 Adversarial second pass by a model of another provider. Check: each answer is in the proposal.
- [ ] 7.2 The e2e step is the failover step of ADR 298 decision 12. Check: `make e2e-ha` with `DUSTPAN_TEST_PG_BIN`.
- [ ] 7.3 `make check` with zero findings. Confirmed by: CI.

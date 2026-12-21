## 1. Fix

- [x] 1.1 SECURITY. Refuse the start of a mutating update under a manual lock in `StartUpdate` of `internal/store/sqlite/updates.go` and `internal/store/postgres/updates.go`. Removal tests: removing the call or the phase rule fails the cases of `pkg/manuallock/manuallocktest/startupdate.go`, and passing a failed read fails `TestStartLockCheckFailsClosedOnAStoreError`, on both stores. The HTTP adapter answers the refusal as it answers the refusal of the service. Check: `go test -timeout 60m -run 'TestManualLockConformance|TestStartLockCheck' ./internal/store/sqlite/ ./internal/store/postgres/` passes.
- [x] 1.2 SECURITY. Give the store the phase of the job from `StartBy` in `pkg/stack/updates.go`. Removal tests: keeping the pass of the caller, or asking the clock for a request with no job, fails `TestAStartGivesTheStoreThePhaseOfItsJob`. Check: `go test ./pkg/stack/` passes.
- [x] 1.3 Set the round-trip budgets of the update cycle, the import and the restore in `internal/servertest/roundtrips_test.go`. Check: `go test -run TestRoundTripsOfRequests ./internal/servertest/` passes with PostgreSQL.
- [x] 1.4 Update `docs/guides/manual-locks.md`. Check: `make docs-lint` passes.
- [x] 1.5 `make check` reports zero findings. Confirmed by: CI.

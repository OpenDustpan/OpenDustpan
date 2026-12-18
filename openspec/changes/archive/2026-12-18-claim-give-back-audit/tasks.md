## 1. Failing tests first

- [x] 1.1 Add `TestGiveBackOnReadErrorWritesDeniedEntry` (one entry for each of the job read, the fence read and the gate read). Check: `go test ./pkg/job -run TestGiveBackOnReadErrorWritesDeniedEntry` fails on main: `job.WithGiveBackAudit` is not defined on main
- [x] 1.2 Add `TestGiveBackBurstWritesOneEntryWithCount`, `TestGiveBackKeepsCountWhenAppendFails` and `TestGiveBackWritesCountOfEarlierWindowOfOtherJob`. Check: `go test ./pkg/job -run GiveBack` fails on main for the same reason

## 2. Fix

- [x] 2.1 Add `pkg/job/givebackaudit.go` and call `auditGiveBack` at the three give-backs of `pkg/job/claimer.go`. Check: `go test -race ./pkg/job -run GiveBack` passes. Removal tests: removing each call fails the test of its give-back, and removing the limiter check fails the burst test
- [x] 2.1a Add `internal/claimdenial` (the adapter of the denial limiter) with its tests. Check: `go test -race ./internal/claimdenial` passes; `go test ./pkg/launcher -run TestLinkedInternalPackages` passes
- [x] 2.2 Give the option in `pkg/dustpan/builtin_stores.go`. Check: `go test -race ./pkg/dustpan -run Claim` passes
- [x] 2.3 Add `TestGiveBackEntryPassesTheStore`, which stores the entry in SQLite. Check: `go test -race ./pkg/job -run GiveBackEntryPassesTheStore` passes

## 3. Docs

- [x] 3.1 Add the section "Read a claim that the server gave back" to `docs/guides/runner-operator-guide.md`. Check: `make docs-lint` passes

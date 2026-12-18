## 1. Build

- [x] Add `swapAttemptStarts` and `swapAttempts` in `internal/servertest/roundtrips_test.go`, and use the first one in `withoutSwapRetries`. Check: `go test -race ./internal/servertest -run TestRoundTrips` passes.
- [x] Compute the expected count of the forced-conflict test from the number of attempts. Check: `go test -race -run TestRoundTripsOfRestoreWithSwapConflict ./internal/servertest` passes with PostgreSQL.
- [x] Add `TestSwapAttempts`. Check: it fails when `swapAttempts` returns a fixed value.

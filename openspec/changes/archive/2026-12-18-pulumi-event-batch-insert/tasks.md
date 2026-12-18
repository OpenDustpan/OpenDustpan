## 1. Build

- [x] 1.1 Write the conformance case `testEventsLargeBatch` in `pkg/store/storetest/updates.go`. Check: `go test -race -run TestUpdatesConformance ./internal/store/postgres/ ./internal/store/sqlite/` passes.
- [x] 1.2 Add the query `AppendEvents` to `internal/store/postgres/queries.sql` and run `make generate`. Check: `sqlc diff` is clean.
- [x] 1.3 Write the multi-row insert for SQLite in `internal/store/sqlite/updates.go`. Check: the case of task 1.1 fails when `ON CONFLICT DO NOTHING` is removed.
- [x] 1.4 Lower the budget of "pulumi event batch of 1000 events" in `internal/servertest/roundtrips_test.go` to 11. Check: `go test -run TestRoundTripsOfRequests ./internal/servertest/` passes on PostgreSQL.

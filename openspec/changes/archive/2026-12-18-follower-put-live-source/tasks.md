## 1. Build

- [x] Add `SourceLive` to `PutTx` and check it in `ApplyPut`. Check: `go test ./internal/store/triggerstore/` passes and fails when the check is removed.
- [x] Add the query for SQLite and PostgreSQL. Check: `sqlc diff` is clean.
- [x] Add the conformance case and the `RemoveSource` hook. Check: `go test -run TestTriggerConformance ./internal/store/sqlite/ ./internal/store/postgres/ ./pkg/trigger/triggertest/` passes.
- [x] Add `CheckFollowerPutDeleteRace` on both stores. Check: `go test -race -run TestFollowerPutDeleteRace ./internal/store/sqlite/ ./internal/store/postgres/` passes.
- [x] Add the unit cases of `CheckDeleteFollowers`. Check: `go test ./internal/store/triggerstore/` fails when the refusal of a normal delete is removed.

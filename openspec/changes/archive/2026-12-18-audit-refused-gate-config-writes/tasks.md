## 1. Build

- [x] Write the test `TestGateConfigRefusedWriteWritesAuditEntry`. Check: it fails when the wrapper is removed from the routes.
- [x] Add `auditGateRefusal` and wire it on the write and delete routes. Check: `go test -race ./internal/api/server/` passes.
- [x] Seed the entry action by scope level and name the scope table in the approval handler comments. Check: `golangci-lint run ./internal/api/server/` reports nothing.

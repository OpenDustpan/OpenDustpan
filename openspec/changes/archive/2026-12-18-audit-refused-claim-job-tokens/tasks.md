## 1. Build

- [x] Write `TestClaimRefusedJobTokenWritesAuditEntry`. Check: it fails when the record call is removed.
- [x] Add `recordClaimTokenRefusal` to `authenticateJobToken`. Check: `go test -race ./internal/api/runnerapi/` passes.
- [x] Name the entry in `docs/guides/claims.md`. Check: `make docs-lint` passes.

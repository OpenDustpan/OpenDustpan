## 1. Build

- [x] Write the conformance case `testCheckHandoffToken`. Check: `go test -race ./pkg/runner/runnertest/` passes.
- [x] Implement `CheckHandoffToken` for SQLite and PostgreSQL. Check: `go test -run TestRunnersConformance ./internal/store/sqlite/ ./internal/store/postgres/` passes.
- [x] Check the token before the nonce in `checkHandoff`. Check: `TestSessionExchangeKeepsNonceOnlyForALiveToken` fails when the check is removed.
- [x] Update the reference page `docs/reference/runner-api.md`. Check: `make docs-lint` passes.

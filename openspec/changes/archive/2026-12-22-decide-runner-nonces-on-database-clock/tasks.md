# Tasks

## 1. Nonce

- [x] 1.1 Remove the time of the caller from `UseNonce` and `UseNonceIf` in `pkg/runner/store.go`, with conformance cases for three clocks.
- [x] 1.2 Decide on the clock of the database in `internal/store/postgres/runner.go` and `internal/store/sqlite/runner.go`.
- [x] 1.3 Test the rotation, the poll, the handoff and the session exchange through HTTP with instances 10 minutes ahead and 10 minutes behind.
- [x] 1.4 Test an insert that waits for the delete of the same nonce on PostgreSQL.

## 2. Audit

- [x] 2.1 Write a denied entry for a repeated and for a stale proof in `internal/api/runnerapi/enforce.go`.
- [x] 2.2 Write the entry `handoff-replaced` in the transaction of `IssueHandoffToken`, and check the fence of the namespace there.
- [x] 2.3 Limit the handoff requests of one claim in `internal/api/runnerapi/limiter.go`.

## 3. Texts and end-to-end

- [x] 3.1 Describe the refusal and the entries in `docs/reference/runner-api.md`.
- [x] 3.2 Run the e2e suite with the runner steps. Check: `make e2e`. Confirmed by: CI.

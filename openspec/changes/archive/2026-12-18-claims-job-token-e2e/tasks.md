## 1. E2E step

- [x] 1.1 Add `TestJobTokenClaimsEndWithTheirJobs` in `e2e/claims_job_token_test.go`.
- [x] 1.2 Mutation check: skip the end of the claims of a terminal job in the SQLite store and see the step fail.

## 2. Check

- [x] 2.1 `make e2e E2E_FOCUS=TestJobTokenClaimsEndWithTheirJobs` passes on SQLite and PostgreSQL.
- [x] 2.2 `golangci-lint run --build-tags e2e,journalrecording ./e2e/` reports nothing.

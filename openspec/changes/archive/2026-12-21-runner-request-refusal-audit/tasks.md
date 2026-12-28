## 1. Failing tests

- [x] 1.1 Write the tests of the scenarios in NEW file `internal/api/runnerapi/request_refusal_test.go`. Check: they fail on main, where no entry exists.

## 2. Build

- [x] 2.1 SECURITY. Record each refusal of the release and of the proof of a runner key in `internal/api/runnerapi/enforce.go`, through NEW file `internal/api/runnerapi/request_refusal.go`. Removal and denial entry tests: `TestReleaseRefusalIsAudited`, `TestRunnerProofRefusalIsAudited`, `TestRunnerStoreRefusalIsAudited`, `TestClaimRouteReleaseRefusalIsAudited`.
- [x] 2.2 SECURITY. Record each refusal of a join in `internal/api/runnerapi/protocol.go`. Removal and denial entry test: `TestJoinRefusalIsAudited`.
- [x] 2.3 SECURITY. Bound the entries with the denial limiter. Test: `TestRequestRefusalFloodIsBounded`.

## 3. Docs and check

- [x] 3.1 List the reasons in `docs/reference/runner-api.md`. Check: `make docs-lint`.
- [x] 3.2 Run the full check. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).

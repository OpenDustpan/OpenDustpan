## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 Test waiting polls in `internal/api/runnerapi/wake_test.go`. Check: `TestPollWakesOnSameInstanceStart` covers the one-second bound, other kinds and competing polls. `TestDispatchRollbackDoesNotWake` covers rollback and duplicate starts. `TestCommitBeforeSubscribe`, `TestRetireDuringWait` and `TestPollRetriesAfterLostSignal` cover the initial claim, retire and fallback.
- [x] 1.2 Test the poll limits. Check: `TestEleventhPollGets429` covers runner isolation, the window edge, Retry-After and nonce reuse. `TestLimiterRefusalCreatesNoPoll` and `TestOnePollAtATime` cover the open poll, drain deadline and independent refusals. `TestIdleLimiterEntryEvicted` advances the clock five minutes.
- [x] 1.3 Test the job session limit. Check: `TestFiftyFirstSessionRequestGets429` covers the 51st request, another session, the denial entry and a retry in the next second.

## 2. Build

- [x] 2.1 Subscribe before the initial claim in `internal/api/runnerapi`. Share a hub in `internal/store/startsignal` across the adapters of one handle. Publish after direct starts, dispatches and cloud sweeps commit. Check: `go test -race ./internal/api/runnerapi/... ./pkg/durable/...` passes with SQLite and PostgreSQL. `TestDurableConformance/local_start` checks the optional subscription port.
- [x] 2.2 Count authenticated polls and job session requests in separate fixed windows. Check: the rate refusals return 429 with Retry-After 1. `TestRunnersConformance/conditional_nonce` covers replay and rollback. `TestPollLimitWithUseNonceOnly` covers the fallback.
- [x] 2.3 Update docs/reference/runner-api.md with the wake and limit behavior. Check: Runner API reference states per-instance count, 10 polls, 50 session requests, Retry-After: 1, 5 minute eviction, and the 5 s fallback.

## 3. Side effects (computed from main)

- [x] 3.1 Regenerate `internal/api/apidesc/openapi.json` with `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description` and run `make clients-generate`. Check: the description has no `/runner/v1` routes. Its SHA-256 stays the same. The generator writes the TypeScript package outside Git. No tracked generated file changes.

## 4. Definition of done

- [x] 4.1 Run both single-instance e2e scenarios with SQLite and PostgreSQL. Check: `TestRunnerLoopPollsRenewsAndHeartbeats` runs the real runner client loop and receives work within 1 second of job dispatch. `TestRunnerRequestLimits` uses `JoinFakeRunner` and a signed launcher session with a shared clock. Poll 11 returns 429 with Retry-After 1. Session request 51 returns 429. Both retries succeed after the test advances the clock by 1 second.
- [x] 4.2 Publish the docs page update and complete the usability check. Check: Docs page states per-instance count, limits, Retry-After, and the 5 s fallback; usability run from the docs page passes.
- [x] 4.3 Run the full check with race, SQLite, and PostgreSQL. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only)

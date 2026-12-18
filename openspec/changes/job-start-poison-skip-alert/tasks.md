## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the implementer's notes (the pull request body) before the first test. Check: the pull request body lists the differences, or says that there are none.
- [ ] 0.2 Identify the production decision that skips a job start after repeated failures. Before task 1.1, show a live test that reaches that decision and distinguishes it from a refusal, a replay and a runner poll skip.

Evidence on `d4cec5d3a2f5`:

- The jobs handler calls `StartOnce` and returns an error on failure (`internal/api/jobs/start.go:134`). Trigger and drift starts call `Start` (`pkg/trigger/jobstarter/jobstarter.go:69`, `internal/driftsvc/driftsvc.go:56`), which delegates to `StartOnce` (`pkg/job/service.go:343`).
- SQLite and PostgreSQL use `jobstore.Store.Create` (`internal/store/sqlite/jobs.go:41`, `internal/store/postgres/jobs.go:44`). It retries `ErrKeyIndex` and returns the result (`internal/store/jobstore/store.go:154`). The service can store a waiting job or return a failure (`pkg/job/service_start.go:923`). None of these paths records repeated start failures and skips the start.
- `DurableClaimer.Claim` skips operations during a runner poll (`pkg/job/claimer.go:270`). Its observer cannot supply the event for this counter.

## 1. Failing tests

- [ ] 1.1 Write the failing tests of the spec scenarios in internal/metrics/poison_skip_test.go (NEW). Check: go test ./internal/metrics/... fails on main
- [ ] 1.2 Verify that one real skip increments the counter once on the authorized `GET /api/server/metrics` route (`internal/api/server/routes.go:169`). Verify that refusals, replays and runner poll skips leave the count unchanged.

## 2. Definition of done

- [ ] 2.1 Wire the counter and the alert into the server and add the docs page. Check: e2e step reads GET /api/server/metrics with an installation administrator access token after 10 skips.
- [ ] 2.2 Check that each error names one command. Check: usability check from the docs page alone.
- [ ] 2.3 Run the full check. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).

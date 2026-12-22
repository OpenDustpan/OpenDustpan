## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the implementer's notes (the pull request body) before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 TestPollSkipCounterCountsJobsAfterTheBound polls a runner with 10, 64, 70 and 69 matching jobs on SQLite and PostgreSQL. The cumulative samples are 0, 0, 6 and 11.
- [x] 1.2 TestProbeMetricsRouteListsTheCounter checks the exact zero sample at startup and the updated sample. TestClaimPollCountsBoundSkips covers the bound. TestClaimSkipsMoveTheMetric covers the built-in store observer. TestFailedClaimDoesNotCountPollSkips and TestClaimAfterAFailedCountStillAssigns cover a failed claim and a failed count.

## 2. Definition of done

- [x] 2.1 Count the matching candidates beyond 64 once per job claim attempt. Both stores use the claim filters. The server publishes the unlabeled dustpan_runner_poll_skipped_jobs_total counter from zero. The count excludes failed claims and stays separate from examined skips.
- [x] 2.1a Publish the zero sample for the existing dustpan_job_claim_poll_skipped_total counter. GET /api/server/metrics accepts a bearer token with server:observe on @server. TestAccountAdministratorCannotReachOperatorActions checks the 403 refusal.
- [x] 2.2 Document the counter and how to find skipped jobs in the existing metrics reference in docs/guides/observe.md.
- [x] 2.3 Agent pre-run (human run-through in person-steps (runner-poll-skip-metric 2.3)): Usability check: an operator finds the counter from the docs page alone. Check: Manual walk of the docs page. Record the transcript in the pull request body.
- [x] 2.4 Run the full check. Check: make check with zero findings. Confirmed by: CI (the agent runs the fast checks only).

## 3. Remaining verification

- [x] 3.1 Drive the runner poll and the metrics read in one end-to-end test: `TestRunnerPollSkipMetric` in `e2e/runner_poll_skip_metric_test.go`, on both stores.
- [x] 3.2 Measure the cost of the count under load. It needs a store read before each claim. The snapshot can differ from the claim if another runner takes work between the two reads. The PostgreSQL count does not lock rows. The count stops at 1,024 rows and reads the index durable_operations_open_kind. On PostgreSQL 18.7 with 2,000,000 rows and 400,000 open, EXPLAIN ANALYZE gives 2.5 ms (was 48 ms) with 2,000 open rows of the polled kind, and 18 ms (was 125 ms) when all 400,000 open rows are of the polled kind. The pull request body has the measurement.

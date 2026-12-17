## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the implementer's notes (the pull request body) before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [ ] 1.1 Add TestPollSkipCounterCountsJobsAfterTheBound for the 70 and 10 matching job scenarios in runnerapi. The claimer stops at one assignment or 64 skipped operations. It cannot count matching jobs beyond that bound. The existing counter measures examined skips, so 70 queued jobs do not imply six skips.
- [x] 1.2 TestProbeMetricsRouteListsTheCounter checks the exact zero sample at startup and the updated sample. TestClaimPollCountsBoundSkips covers the bound. TestClaimSkipsMoveTheMetric covers the built-in store observer.

## 2. Definition of done

- [ ] 2.1 Count unexamined matching jobs after the candidate bound. This needs a store count with the poll eligibility filters. Keep it separate from the existing skipped operations count.
- [x] 2.1a Publish the zero sample for the existing dustpan_job_claim_poll_skipped_total counter. GET /api/server/metrics accepts a bearer token with server:observe on @server. TestAccountAdministratorCannotReachOperatorActions checks the 403 refusal.
- [x] 2.2 Document the counter and how to find skipped jobs in the existing metrics reference in docs/guides/observe.md.
- [ ] 2.3 Agent pre-run (human run-through in person-steps (runner-poll-skip-metric 2.3)): Usability check: an operator finds the counter from the docs page alone. Check: Manual walk of the docs page. Record the transcript in the pull request body.
- [ ] 2.4 Run the full check. Check: make check with zero findings. Confirmed by: CI (the agent runs the fast checks only).

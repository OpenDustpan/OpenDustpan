## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the implementer's notes (the pull request body) before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 Test the scenarios in the job conformance suite, `pkg/job/jobtest`, on SQLite and PostgreSQL: `testCancelQueued`, `testCancelQueuedAfterPlan`, `testCancelAwaitingApproval`, `testCancelDispatched`, `testCancelBetweenClaims`, `testCancelRunning`, `testCancelAwaitingState`, `testReleaseCancel`, `testFinishCancel`, `testDeliveredFinishCancel`, `testExpiryDuringCancel`, `testCancelClaimExpires`, `testDamagedCancelKeepsOperation` and `RunCancelRollback`. `TestCheckCancel` and `TestJobActionRoutesCancelMapsTheErrorsOfTheService` cover the refusal. Check: `go test -timeout 60m -run 'TestJobConformance|TestRecorderConformance|TestJobCancelRollback' ./internal/store/sqlite ./internal/store/postgres` passes. The behavior was on main before the tests, so they do not fail there. Each new test fails with a fault in the store code.

## 2. Side effects

- [x] 2.1 The round-trip budget of the cancel is the row `job cancel` of `internal/servertest/roundtrips_test.go`. The change adds no request flow.
- [x] 2.2 The change adds no route and no field, so the API description and the clients do not change.

## 3. Definition of done

- [x] 3.1 `TestCancelClaimedJob` in `e2e/job_cancel_claim_test.go` cancels a claimed job with the access token of a developer who holds `job:cancel`, on both stores. It reads canceling, gives back the claim with the runner key, and reads canceled in the job and in its operation. It does not check the stop of a tool process.
- [x] 3.2 The guide page is `docs/guides/job-cancel.md`. An agent did the pre-run of the usability check from the page. The human run-through is in `person-steps` (job-cancel-ends-durable-record 3.2). Confirmed by: CI.

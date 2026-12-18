## 1. Failing tests

- [x] 1.1 Add the conformance case `a principal made again with the subject of the job starter is not the job starter` in `pkg/jobtoken/jobtokentest/issue_cases.go`. Check: the case fails when the store resolves the job starter by the ID of the token.
- [x] 1.2 Add `TestSessionCredentialsStarterRecreated` and `TestSessionCredentialsStarterRecordOfAnother` in `internal/api/runnerapi/session_credentials_test.go`. Check: the second test fails when the ID check of the route is removed.
- [x] 1.3 Add `TestStartRecordsTheStarterID` in `pkg/job/service_test.go`.

## 2. Implementation

- [x] 2.1 Add `Job.StartedByID` and store it in the job body.
- [x] 2.2 Set it in `Service.Start`.
- [x] 2.3 Read the starter by ID in the credentials route and in both token stores, and regenerate with `sqlc generate`.
- [x] 2.4 Compare the starter ID with the job in `jobtoken.Service.Issue` too, and refuse a stored job body whose starter ID does not have the form of a principal ID.

## 3. Check

- [x] 3.1 `make test-changed` and the conformance suites pass on both dialects.

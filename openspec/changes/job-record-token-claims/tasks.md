## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add a failing table test that a source filter protects a ref only on an exact name, in NEW file pkg/source/filter_protects_test.go. The table holds a listed name, a glob, a prefix, an empty ref, a ref with a newline and a case change. Check: NEW test `TestFilterProtects` fails on main
- [ ] 1.2 Add a failing test of the job service in NEW file pkg/job/service_refprotected_test.go: a start from a protected ref sets the flag, a start from another ref and a start with no port keep it `false`, a failing port refuses the start with no job, and a planner that sets the flag does not change the result. Check: NEW test `TestStartFixesRefProtected` fails on main
- [ ] 1.3 SECURITY. Add a failing hostile test for the adapter of the port in NEW file pkg/dustpan/jobrefprotected_internal_test.go: an unreadable filter returns an error, a filter of another namespace does not count, and a glob name does not match. Check: NEW test `TestJobRefProtectedAdapter_HostileInput` fails on main
- [ ] 1.4 Add a failing conformance test that the job store keeps the flag in NEW file pkg/job/jobtest/refprotected.go and registers it in pkg/job/jobtest/jobtest.go. The test creates a job with the flag `true` and a job with the flag `false`, reads both, and reads a body with no flag as `false`. No route: the test calls the job store only. Check: NEW test `testCreateRefProtected` fails on main, because `pkg/job/job.go:302` (type Spec) has no field `RefProtected`
- [ ] 1.5 SECURITY. Add a failing handler test in NEW file internal/api/jobs/start_refprotected_test.go that a start body with `refProtected` answers 400 and creates no job, and that the job answer shows the flag. Check: NEW test `TestStartRefusesRefProtectedField` fails on main

## 2. The job record source

- [ ] 2.1 Add the method that tells whether a ref is protected to the source filter in pkg/source/filter.go. The task adds the NEW top-level test `TestFilterProtects` in a `_test.go` file of `pkg/source`, so that the Check runs it. Check: `go test ./pkg/source/... -run TestFilterProtects -count=1` passes
- [ ] 2.2 SECURITY. Add the NEW field `RefProtected` to the spec in pkg/job/job.go, add the port and its config field in pkg/job/service.go, and set the field after the planner. The task adds the NEW top-level test `TestStartFixesRefProtected` in a `_test.go` file of `pkg/job`, so that the Check runs it. Check: `go test ./pkg/job/... -run TestStartFixesRefProtected -count=1` passes
- [ ] 2.3 Add the adapter of the port over the source filters in NEW file pkg/dustpan/jobrefprotected.go, and wire it in pkg/dustpan/jobservice.go. The task adds the NEW top-level test `TestJobRefProtectedAdapter` in a `_test.go` file of `pkg/dustpan`, so that the Check runs it. Check: `go test ./pkg/dustpan/... -run TestJobRefProtectedAdapter -count=1` passes
- [ ] 2.4 Store the field in the spec body in internal/store/jobstore/body.go. The task adds the NEW top-level test `TestJobBodyRefProtected` in a `_test.go` file of `internal/store/jobstore`, so that the Check runs it. Check: `go test ./internal/store/jobstore/... -run TestJobBodyRefProtected -count=1` passes
- [ ] 2.5 Show the field in the job answer in internal/api/jobs/serve.go, and regenerate the API description and the clients with `make generate`. The task adds the NEW top-level test `TestJobAnswerShowsRefProtected` in a `_test.go` file of `internal/api/jobs`, so that the Check runs it. Check: `go test ./internal/api/jobs/... -run TestJobAnswerShowsRefProtected -count=1` passes

## 3. Definition of done

- [ ] 3.1 Add an e2e step that starts one job from a protected ref and one from another ref against a real server through `POST /api/dustpan/v1/namespaces/{namespace}/jobs` with an access token, and reads both flags from the job answer. The step is in NEW file e2e/job_ref_protected_test.go. Check: E2E step shows `refProtected` true for the protected ref and false for the other.
- [ ] 3.2 Write the docs page text for the job facts in docs/guides/state-write-gates.md: which facts the server fixes at start, that a later change of the source filter does not change a job, and that a branch name is exact. Check: Docs page ships in the same pull request. `make docs-lint` passes on each edited guide.
- [ ] 3.3 Run usability check of the namespace administrator path: a person reads the docs page, sets one protected branch with the commands of the page, starts two jobs and reads the flag of each. Check: the person reaches the end of the page with the commands of the page alone, and each refusal shows its exact error text.
- [ ] 3.4 Run full check suite Check: `make check` passes with zero findings. Confirmed by: CI (the agent runs the fast checks only)

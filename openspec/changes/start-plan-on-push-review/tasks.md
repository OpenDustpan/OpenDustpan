## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. failing tests

- [ ] 1.1 Write failing conformance cases for Trigger Paths in `pkg/trigger/readcheck_test.go` (existing test file of package pkg/trigger). Check: The Paths conformance cases fail on main.
- [ ] 1.2 Write failing dispatcher tests for match, paths, fork refusal and replacement in `pkg/trigger/dispatcher_reviewrequest_test.go` (NEW). BLOCKED by the Forge port event, which feeds the dispatcher. Check: The dispatcher tests fail on main.
- [ ] 1.3 Write failing tests in `pkg/trigger/dispatcher_reviewrequest_test.go` (NEW) and at the profile open of the job service: a forge plan of a branch that is not protected, a branch whose protection read fails, and a branch that loses its protection between the job start and the profile open. Each opens no profile and fails with `job.ErrSecretsWithheld`. The error names `reviewRequestPlans.profiles` and its value `none`, and says that the setting is not available yet. The third case also writes one denied audit entry. Add hostile rows at the profile open of the job service, in the same NEW file: a plan of an unprotected ref with the source kind api, schedule and trigger; a plan started by a commit hash with no ref; a plan started by a file set with no ref. Each opens no profile under `none` and fails with `job.ErrSecretsWithheld`. Add one row for an api plan of a protected ref that the ref rule does not refuse. Check: the tests fail on main.
- [ ] 1.4 Add the failing tests `TestPushTriggerRefusedWithoutRunnerPool` and `TestPushWithoutRunnerPoolStartsNoPlan` in pkg/trigger/dispatcher_reviewrequest_test.go for the requirements of a missing runner pool: the 409 answer with `runner.pool-required` and its errorArgs, and no write. The due test reads the audit entry with the code. One row: a caller without the action, in a namespace with no runner pool, gets the existing denial (403 or 404), never 409. A mutant that moves the pool check before the authorization check fails that row. Check: `go test ./pkg/trigger/ -run 'TestPushTriggerRefusedWithoutRunnerPool|TestPushWithoutRunnerPoolStartsNoPlan'` fails on main.

## 2. Side effects (computed from main)

- [ ] 2.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request

## 3. definition of done

- [ ] 3.1 Implement Paths, Dispatcher.ReviewRequest, source kind forge and ordered replacement. BLOCKED by the Forge port event for the wiring. Check: The unit and conformance tests pass.
- [ ] 3.2 Keep the authorization actions of the trigger routes `POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` with an access token. Check: The route test passes.
- [ ] 3.3 Add an e2e step on a fake forge in the NEW file e2e/start_plan_on_push_review_test.go. The step sends a push to a review request on the fake forge through the push intake route `POST /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/triggers` setup with an access token, then reads the plan job. BLOCKED by git-host-webhook-intake-post. Check: The e2e step shows a plan, no plan, a fork audit entry and a replaced plan.
- [ ] 3.4 Write the NEW docs page docs/guides/push-plans.md about push plans and the fork rule, run the usability check and run make check (the existing Make target in Makefile:14). Check: make check reports zero findings. Confirmed by: CI (the agent runs the fast checks only). `make docs-lint` passes on each edited guide.
- [ ] 3.5 Implement the profile rule of the ref for every source kind: no profile open for a ref that is not protected, or for a plan with no ref (a start by a commit hash or by a file set), at the start and again at each profile open, fail closed on a read error, with an audit entry. Check: the tests of 1.3 pass.

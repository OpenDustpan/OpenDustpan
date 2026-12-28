## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [ ] 1.1 Add failing tests for branch apply on the exact head and default refusal in NEW file pkg/dustpan/premergeapply_test.go. Check: TestPreMergeApplyStartsFromBranchHead fails on main.
- [ ] 1.2 Add failing test for moved head, older-head approval and missing approval in NEW file pkg/dustpan/premergeapply_test.go. Check: TestPreMergeApplyRefusesStaleApproval fails on main.
- [ ] 1.3 Add failing test for no plan on the exact head in NEW file pkg/dustpan/premergeapply_test.go. Check: TestPreMergeApplyRefusesMissingPlan fails on main.
- [ ] 1.4 Add failing test for the re-check before the first change and for a forge failure in NEW file pkg/dustpan/premergeapply_test.go. Check: TestPreMergeApplyStopsOnHeadMoveBeforeFirstChange fails on main.
- [ ] 1.5 Add failing test for two concurrent branch apply requests on one unit in NEW file pkg/dustpan/premergeapply_test.go. Check: TestPreMergeApplyConcurrentRefusedAsLocked fails on main.
- [ ] 1.6 Add failing test for a unit value that a wider level overrides in NEW file pkg/dustpan/premergeapply_test.go. Check: TestPreMergeApplyFollowsTheEffectiveTiming fails on main.
- [ ] 1.7 Add the failing tests `TestPreMergeApplyRefusedWithoutRunnerPool` in pkg/dustpan/premergeapply_test.go for the requirements of a missing runner pool: the 409 answer with `runner.pool-required` and its errorArgs, and no write. One row: a caller without the action, in a namespace with no runner pool, gets the existing denial (403 or 404), never 409. A mutant that moves the pool check before the authorization check fails that row. One more row: a job start with no pool writes an audit entry with the code and leaves no queued job. Check: `go test ./pkg/dustpan/ -run 'TestPreMergeApplyRefusedWithoutRunnerPool'` fails on main.

## 2. Side effects (computed from main)

- [ ] 2.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 3. Definition of done

- [ ] 3.0 Accept pre-merge: set `PreMergeApply` of the unit settings service in `pkg/dustpan/unitsettings.go` in the same pull request that starts the apply, and remove the text of the refusal from `docs/reference/unit-settings-api.md`. Check: the e2e step writes pre-merge and the API shows it as the effective value. A restored backup can hold pre-merge already: before this step, decide how the server treats such a value and write it in the docs page.
- [ ] 3.1 Implement the read of the effective applyTiming, wiring, the job start route with its authorization actions and preMergeGuard. Check: `GET /api/dustpan/v1/namespaces/{namespace}/units` shows the effective value.
- [ ] 3.2 Add e2e step in NEW file e2e/pre_merge_apply_test.go. The step calls the job start route and uses the access token credential of the fake forge. It is BLOCKED until the route open question fixes the route and the token. Check: BLOCKED by the route open question.
- [ ] 3.3 Write the docs page in NEW file docs/guides/pre-merge-apply.md in the same pull request. Check: Docs page states the project does not recommend pre-merge apply. `make docs-lint` passes on each edited guide.
- [ ] 3.4 Run usability check and full checks. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).

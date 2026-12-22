## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and confirm that the change order core is on main. ADR 429 decision 4 withdrew run-all-on-runner-dependency-gated-apply, so this task waits for the new version of this change. Record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add `TestSkipFrom` (table: a chain, a fan-out, a diamond, a unit with no dependents) in NEW file `pkg/changeorder/skip_test.go`. Check: it fails on main and passes after the change.
- [ ] 1.2 Add `TestFailedApplySkipsDependents` in the conformance suite of the change order store: units `a`, `b`, `c`, where `b` depends on `a` and `c` has no edge, and the apply of `a` fails. Check: it fails on main and passes after the change. `b` is `skipped` for `a` and its job, `c` applies, and the change order is `partially-applied`.
- [ ] 1.3 Add `TestStartFailureSkipsDependents` in the same suite. Check: a start failure of `a` makes `b` `skipped` for `a` with an empty job.
- [ ] 1.4 Add `TestSkippedUnitNeverStarts` in the same suite: a sync for a succeeded dependency of a skipped unit. Check: no apply job of the skipped unit starts.

## 2. Build

- [ ] 2.1 Add `skipFrom` in NEW file `pkg/changeorder/skip.go`. Check: test 1.1 passes.
- [ ] 2.2 Write the skipped applies in the `ObserveJob` transaction and in the transaction of a start failure, with the columns and the check of the Contract in both dialects (`make generate`). Check: tests 1.2, 1.3 and 1.4 pass, and `sqlc diff` is clean.
- [ ] 2.3 Show `skipped` and `skippedFor` in the change order API, and regenerate the API description and the clients with their generators. Check: `TestChangeOrderShowsSkipped` reads `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}`.

## 3. Definition of done

- [ ] 3.1 Add the e2e step in NEW file `e2e/run_all_on_runner_failure_test.go`: a real runner over 3 units, where `b` depends on `a`, `c` has no edge, and the provider of `a` fails at the apply. Check: `a` has a failed apply job and no new state version, `b` is `skipped` with no apply job, `c` has a new state version, and the change order is `partially-applied`.
- [ ] 3.2 Add the failure section to `docs/guides/terragrunt-run-all.md` in the same pull request: read the failed unit, read why the dependents were skipped, and attach a new plan revision. Check: a Go e2e test runs each command of the page against the e2e test server, and `make docs-lint` passes.
- [ ] 3.3 Agent pre-run (human run-through in person-steps (failure-in-one-unit 3.3)): the developer finds the failed unit and retries from the docs page alone. Check: the transcript is in the pull request body.
- [ ] 3.4 Run the full check suite. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only)

## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and confirm that the change order core and run-all-on-runner-discovery are on main. Record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add `TestApplyOrderReady` (table: a chain, a fan-in, a unit with no change, no edges) in NEW file `pkg/changeorder/applyorder_test.go`. Check: it fails on main and passes after the change.
- [ ] 1.2 Add `TestApplyWaitsForDependency` (chain `a`, `b`, `c`) in the conformance suite of the change order store. Check: it fails on main and passes after the change. The apply job of `b` starts only after the apply job of `a` succeeded.
- [ ] 1.3 Add `TestApplyNoOrderWithoutDiscovery` in the same suite. Check: a change order with no discovery job starts all its apply jobs at the apply request.
- [ ] 1.4 Add `TestApplyStartsOnceOnRepeatedSync` in the same suite: two `ObserveJob` calls for the same succeeded job, and two dependencies that end in the same moment. Check: each later apply job starts one time.

## 2. Build

- [ ] 2.1 Add `applyOrder`, `newApplyOrder` and `ready` in NEW file `pkg/changeorder/applyorder.go`. Check: test 1.1 passes.
- [ ] 2.2 Use `applyOrder` in `changeorder.apply` and in the `ObserveJob` transaction, and start the ready applies in `changeorder.sync`, in both SQL adapters. Check: tests 1.2, 1.3 and 1.4 pass.
- [ ] 2.3 Show `waiting` and `waitingFor` in the change order API, and regenerate the API description and the clients with their generators. Check: `TestChangeOrderShowsWaiting` reads `GET /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}`.

## 3. Definition of done

- [ ] 3.1 Add the e2e step in NEW file `e2e/run_all_on_runner_order_test.go`: a real runner applies a chain `a`, `b`, `c`. Check: the start time of each apply job is after the end of the apply job of its dependency.
- [ ] 3.2 Add the order section to `docs/guides/terragrunt-run-all.md` in the same pull request. Check: a Go e2e test runs each command of the page against the e2e test server, and `make docs-lint` passes.
- [ ] 3.3 Agent pre-run (human run-through in person-steps (run-all-on-runner-dependency-gated-apply 3.3)): the developer follows the order of the applies from the docs page alone. Check: the transcript is in the pull request body.
- [ ] 3.4 Run the full check suite. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only)

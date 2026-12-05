## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and confirm that the change order core and run-all-on-runner-discovery are on main. Record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add `TestDiscoveryAttachStartsOnePlanJobPerUnit` (3 units) in NEW file `pkg/changeorder/discovery_fanout_test.go`. Check: it fails on main and passes after the change. Each plan job has the unit of a distinct workspace and the author as its actor.
- [ ] 1.2 Add `TestDiscoveryApplyStartsOneApplyJobPerChangedUnit` (3 units, 1 with no change) in the same file. Check: it fails on main and passes after the change. 2 apply jobs start, and each names the stored plan of its unit.

## 2. Build

- [ ] 2.1 SECURITY. Make `changeorder.plan` take its actor from the authors of the change order, and check `unit:run-plan` of the author on each unit. Check: removal test `TestDiscoveryPlanRunsAsAuthor` attaches with an author with no `unit:run-plan` on one unit, the actor check skipped upstream, and gets that unit plan `failed` with the reason `denied`; denial-entry test `TestDiscoveryPlanDenialAudited` reads the audit entry with the outcome denied.
- [ ] 2.2 SECURITY. Keep the start check of the job service as a second layer, with a defense-in-depth comment. Check: removal test `TestDiscoveryTokenCannotStartPlanJob` starts a plan job with the token of the discovery job straight at the job service and is denied; denial-entry test reads the denied start entry.

## 3. Definition of done

- [ ] 3.1 Add the e2e step in NEW file `e2e/run_all_on_runner_fanout_test.go`: a real runner runs a discovery job over 3 units, then 3 plan jobs, an approval, the apply request and 3 apply jobs. Check: each apply job holds the lock of its own workspace and writes 1 state version and 1 history entry of its own workspace.
- [ ] 3.2 Add the plan and apply section to `docs/guides/terragrunt-run-all.md` in the same pull request. Check: a Go e2e test runs each command of the page against the e2e test server, and `make docs-lint` passes.
- [ ] 3.3 Agent pre-run (human run-through in person-steps (run-all-on-runner-fanout-plan-apply-jobs 3.3)): the developer completes the plan, the review and the apply from the docs page alone, and each error names the one command that helps. Check: the transcript is in the pull request body.
- [ ] 3.4 Run the full check suite. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only)

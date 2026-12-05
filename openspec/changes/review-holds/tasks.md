## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and confirm that the change order core, run-all-on-runner-discovery and run-all-on-runner-fanout-plan-apply-jobs are on main. Record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Hostile tests

- [ ] 1.1 SECURITY. Add `TestDiscoveryTokenCannotApproveOrApply` in NEW file `internal/api/changeorder/discovery_review_test.go`: the token of a running discovery job calls the reviews route with `approve`, the apply route and the jobs start route for an apply job of a unit of its change order. Check: removal test: each call gets 403 with the missing action, and no apply job exists; denial-entry test `TestDiscoveryTokenDenialsAudited` reads 3 audit entries with the outcome `denied`.
- [ ] 1.2 SECURITY. Add `TestRequesterCannotApprove` in NEW file `internal/changeordersvc/discovery_review_test.go`: the requester of the discovery job approves revision 1 through the service, the handler skipped. Check: removal test: `changeorder.ErrSelfApproval`, and no signature exists; denial-entry test `TestRequesterSelfApprovalAudited` reads the refused review entry.
- [ ] 1.3 SECURITY. Add `TestApplyRefusedBeforeApprovalAndOnOldDigest` to the conformance suite of the change order store: an apply of a discovery change order in `ready`, and an apply with the digest of revision 1 after revision 2 is attached, with the service checks skipped. Check: removal test: `ErrNotApproved` and `ErrPlanChanged`, and no apply job starts; denial-entry test `TestApplyRefusalAudited` reads each refused apply entry. Both SQL adapters run the suite.
- [ ] 1.4 SECURITY. Add `TestRunnerCannotStartFanOutApply` in NEW file `internal/api/jobs/fanout_apply_test.go`: a runner token and the discovery token start an apply job of a unit of the change order straight through the jobs API. Check: removal test: 403, and no job exists; denial-entry test reads the denied start entry.
- [ ] 1.5 Add `TestApplyAfterApprovalStartsOnce`: an eligible approver approves, a person asks for the apply twice with the same digest. Check: one apply job for each changed unit, with the idempotency key `<change order ID>/<revision>/<unit ID>/apply`.

## 2. Definition of done

- [ ] 2.1 Extend the e2e step in `e2e/run_all_on_runner_discovery_test.go`: after the plan jobs of 3 units end, the e2e test provider records zero apply calls and the units have zero new state versions; the approval and the apply request follow; then each changed unit has one apply call and one new state version. Check: the e2e step passes with real `terragrunt` and `tofu` binaries.
- [ ] 2.2 Add the section "The review holds" to `docs/guides/terragrunt-run-all.md`: the approval, the apply request with the digest, and each error with the one command that helps. Check: a Go e2e test runs each command of the section against the e2e test server, and `make docs-lint` passes.
- [ ] 2.3 Agent pre-run (human run-through in person-steps (review-holds 2.3)): the developer gets a reviewer approval and asks for the apply from the docs page alone. Check: the transcript is in the pull request body.
- [ ] 2.4 Run the full check suite. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only)

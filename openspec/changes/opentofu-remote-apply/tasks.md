## 0. Conditions

- [ ] 0.1 `cli-driven-remote-execution`, #5662, the claim of the apply phase and the state write of the job token are on main. Check: a runner job with the operation `apply` runs to `succeeded` in an e2e test that uses no SQL.
- [ ] 0.2 Read each fact of "What main already does" on the current main. Check: the pull request body lists the differences, or says that there are none.

## 1. The request to apply

- [ ] 1.1 Conformance first: cases for `RequestApply` in `pkg/job/jobtest`, one for each error of the Contract. Check: the cases fail before the adapter has the method.
- [ ] 1.2 The gate type `apply-request`, `RequestApply` and the store adapters. Check: the suite passes on SQLite and PostgreSQL.
- [ ] 1.2a The code on main that knows two gate types or one shape of phases: `validStoredGates` and `boundApprovals` in `pkg/job/defaults.go` take the new gate type, with the plan binding of the request. Check: a dispatch test with a stored `apply-request` gate, and one with an unknown type that stays refused.
- [ ] 1.3 SECURITY. The count by gate type. Test: `TestRequestIsNoApproval` and `TestApprovalIsNoRequest`, sent straight to the store. Removal test: remove the compare of the type, and both fail. Denial entry test: `TestRequestApplyDenied` reads the entry with the outcome denied.
- [ ] 1.4 SECURITY. The dispatch with an open gate. Test: `TestDispatchNeedsApplyRequest`. Removal test: remove the check, and it fails. Denial entry: none, a dispatch is an event of the server.
- [ ] 1.4a `phase-done` and `need-approval` in one transaction, and the dispatch by the call that fills the last gate. Check: `TestConfirmableAfterPlan` reads the run directly after the plan phase with no tick of the reconcile, and `TestDispatchAfterLastGate` claims the apply phase with no tick.
- [ ] 1.4b SECURITY. An enforced gate of `change.planned` or `change.apply` refuses the start and the claim. Test: `TestApplyGateNotEvaluated`, one row for each point at the start and at the claim, and one for a plan-only job under the same gate, which starts. Removal test: remove a point from `Enforced`, and a row fails. Denial entry test: the same test reads the entry.
- [ ] 1.4c SECURITY. The requester at the dispatch, and the limit of `allowSelf` for the requester. Test: `TestRequesterLostAction`, with a row for an error of the authorizer, and `TestRequesterIsNoSecondPerson`, with a row for each order of the request and the approval. Removal test: remove each check, and its test fails. Denial entry test: the lost action writes a denied entry.
- [ ] 1.4d `DiscardRequest`. SECURITY. Test: `TestDiscardDenied` with the planner role, a holder of `job:cancel` only and a job token. Removal test: remove the check of the service, and it fails. Denial entry test: the same test reads the entry.
- [ ] 1.4e The calls at the same time: approve, request, cancel, discard and expire, in pairs. Check: `TestApplyRaces` on SQLite and PostgreSQL ends each pair in one state of the table, and never applies after a reject or a cancel.
- [ ] 1.4f The end of the wait. Conformance first. Check: `TestApprovalWaitExpires` has one row for the timeout of a gate, one for the default and one for the plan age. Each ends the job `expired` with its reason, and the unit takes a new job. A job with `replan` and a plan above the maximum age keeps waiting.
- [ ] 1.5 `StalePlan` with the value `fail`. Check: `TestStaleCLIRunFails` has one row for each of the three causes and ends the job `failed` with the text of that cause, and `TestStaleJobReplans` shows that each other job plans again.

## 2. The TFE routes of the apply

- [ ] 2.1 The e2e step first: `tofu apply` with `yes` in `e2e/remote_apply_test.go`. Check: it fails before 2.2 with the speculative-only error, and then shows both logs and one state version by the job token.
- [ ] 2.2 `speculative=false`, `actions/apply`, `actions/discard`, `GET /applies/{apply_id}` and the map of a run. Check: `TestRunMap` has one row for each row of the table in `design.md` and one for an unknown state.
- [ ] 2.3 SECURITY. The authorization of the actions. Test: `TestRemoteApplyDenied` with the planner role, a holder of `job:approve` only and a run of another namespace. Removal test: remove the check at the handler, and then at the service, and a row fails each time. Denial entry test: the same test reads the entry.
- [ ] 2.4 E2e: the answer `no` ends the run `discarded` with no state version.
- [ ] 2.5 E2e: an approval default needs another person. After `yes` the CLI waits, the test approves through the API, and the CLI shows the apply.
- [ ] 2.6 E2e: a state write between the plan and `yes` ends the run `errored` with the text of ADR 452 decision 3.

- [ ] 2.7 The answer of the apply log for an apply that did not run (decisions 13 and 14). Check: `TestApplyLogNotRun` has one row for each reason: a log with 3 lines before the text, or a 422. Each e2e step of a refusal finds the text on the terminal, and the exit code is 1.
- [ ] 2.7a E2e: a rejection and an end of the wait, while the CLI waits. Check: the text of the reason and exit code 1.
- [ ] 2.8 SECURITY. The masker of the apply phase. Test: an e2e step prints a secret `-var` from a provisioner in the apply, and the log holds the mask. Removal test: do not add the values, and it fails. Denial entry: none.
- [ ] 2.9 A plan with no change. The plan step uses `-detailed-exitcode`, and the launcher reports exit code 2 as a success with changes. Check: `TestPlanWithoutChange` ends the job `succeeded` with no apply phase, and the e2e step shows `planned_and_finished`.

## 3. The arguments and the cancel

- [ ] 3.1 The operations `destroy` and `refresh` with two phases for a CLI run. `PhasesFor` gets the source kind, also in its callers `matchesPhases`, `pkg/gate/jobgate` and `pkg/runner/executor.go`. Check: e2e with `-destroy`, by a principal with `unit:run-destroy` only, and with `-refresh-only`.
- [ ] 3.2 `target-addrs` and `replace-addrs` for an apply, with the parser of the plan change. The audit entry of the start marks a run with addresses as targeted (ADR 310 decision 2). Check: `TestTargetedApply` reads the mark, with the address `aws_instance.a["key"]`.
- [ ] 3.3 E2e: Ctrl-C and `yes` during the apply. Check: the job ends `failed` or `canceled` as ADR 100 decision 7 says, and the state lock is free.

## 4. `auto-apply`

- [ ] 4.1 Condition: a job has a decision record of `change.planned`, and a second evaluation counts the signatures, so that a requirement with all its approvals no longer gives `awaiting-approval`. Until then the server refuses `auto-apply` at the start, and the refusal names `tofu apply` with no flag. Check: `TestAutoApplyRefused`.
- [ ] 4.2 SECURITY. The request of the starter after the plan. Test: `TestAutoApplyNeedsRecord`: no record, `autoApply: false`, an open approval gate and a starter that lost `unit:run-apply` each leave the gate open. Removal test: remove each condition, and its row fails. Denial entry test: the lost action writes a denied entry.
- [ ] 4.3 E2e: `tofu apply -auto-approve` applies with no requirement, and waits in `confirmed` with an approval default. After the approval it applies with no other call. With a `warn` gate in `enforce` mode it stays `confirmed`.

## 5. The saved cloud plan

- [ ] 5.1 `provisional` configuration versions and `save-plan`. Check: e2e with `tofu plan -out FILE` and `tofu apply FILE`.
- [ ] 5.2 E2e: `tofu apply -auto-approve FILE`, for each OpenTofu version of the matrix. When the CLI of a version sends `actions/apply`, the run applies. OpenTofu 1.12.7 sends none. Check for such a version: the CLI shows the text of decision 14 of `design.md` and ends with exit code 1, the run stays `planned_and_saved`, and `tofu apply FILE` then applies it.
- [ ] 5.3 A plan above the maximum age. Check: `is-confirmable` is false, and `actions/apply` answers 409.

## 6. The `remote` backend

- [ ] 6.1 E2e first: `tofu plan` and `tofu apply` with the `remote` backend, with the workspace setting `auto-apply` off and on.
- [ ] 6.2 `terraform-version` is the version that the pool of the unit reports. Check: a pool with no online runner gives the last reported version, and the docs name the refusal of the CLI for another version.
- [ ] 6.3 SECURITY. A new pool of the workspace, set with `agent-pool-id`, never moves a job that waits for its apply: the apply phase runs on the pool of the job. Task 5.1d of `cli-driven-remote-execution` builds the write. Test: `TestApplyKeepsItsPool` sets another pool after the plan and then confirms the apply, and a runner of the new pool cannot claim it. Removal test: read the pool from the unit settings at the claim, and it fails. Denial entry test: the refused claim writes the entry that each refused claim writes.

## 7. Definition of done

- [ ] 7.1 The sections of `docs/guides/remote-execution.md`. Check: an e2e test runs each command of the page as written.
- [ ] 7.1a The new terms are in `GLOSSARY.md`: request to apply, saved cloud plan.
- [ ] 7.2 `make check` and `make e2e` pass.
- [ ] 7.3 The usability check: a person follows the page from the setup to an apply that another person approves. The transcript is in the pull request body.

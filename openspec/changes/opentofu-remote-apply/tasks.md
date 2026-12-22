## 0. Conditions

- [ ] 0.1 `cli-driven-remote-execution`, #5662, the claim of the apply phase and the state write of the job token are on main. Check: a runner job with the operation `apply` runs to `succeeded` in an e2e test that uses no SQL.
- [ ] 0.2 Read each fact of "What main already does" on the current main. Check: the pull request body lists the differences, or says that there are none.

## 1. The request to apply

- [ ] 1.1 Conformance first: cases for `RequestApply` in `pkg/job/jobtest`, one for each error of the Contract. Check: the cases fail before the adapter has the method.
- [ ] 1.2 The gate type `apply-request`, `RequestApply` and the store adapters. Check: the suite passes on SQLite and PostgreSQL.
- [ ] 1.3 SECURITY. The count by gate type. Test: `TestRequestIsNoApproval` and `TestApprovalIsNoRequest`, sent straight to the store. Removal test: remove the compare of the type, and both fail. Denial entry test: `TestRequestApplyDenied` reads the entry with the outcome denied.
- [ ] 1.4 SECURITY. The dispatch with an open gate. Test: `TestDispatchNeedsApplyRequest`. Removal test: remove the check, and it fails. Denial entry: none, a dispatch is an event of the server.
- [ ] 1.5 `StalePlan` with the value `fail`. Check: `TestStaleCLIRunFails` ends the job `failed` with the text of ADR 452 decision 3, and `TestStaleJobReplans` shows that each other job plans again.

## 2. The TFE routes of the apply

- [ ] 2.1 The e2e step first: `tofu apply` with `yes` in `e2e/remote_apply_test.go`. Check: it fails before 2.2 with the speculative-only error, and then shows both logs and one state version by the job token.
- [ ] 2.2 `speculative=false`, `actions/apply`, `actions/discard`, `GET /applies/{apply_id}` and the map of a run. Check: `TestRunMap` has one row for each row of the table in `design.md` and one for an unknown state.
- [ ] 2.3 SECURITY. The authorization of the actions. Test: `TestRemoteApplyDenied` with the planner role, a holder of `job:approve` only and a run of another namespace. Removal test: remove the check at the handler, and then at the service, and a row fails each time. Denial entry test: the same test reads the entry.
- [ ] 2.4 E2e: the answer `no` ends the run `discarded` with no state version.
- [ ] 2.5 E2e: an approval default needs another person. After `yes` the CLI waits, the test approves through the API, and the CLI shows the apply.
- [ ] 2.6 E2e: a state write between the plan and `yes` ends the run `errored` with the text of ADR 452 decision 3.

## 3. The arguments and the cancel

- [ ] 3.1 The operations `destroy` and `refresh` with two phases for a CLI run. Check: e2e with `-destroy` and `-refresh-only`.
- [ ] 3.2 SECURITY. The parser of resource addresses, for `target-addrs` and `replace-addrs`. Test: `TestResourceAddressHostile` and the fuzz target `FuzzResourceAddress`. Removal test: remove a rule, and its row fails. Denial entry: none, a value that is not valid is a 422 and not a denial.
- [ ] 3.3 E2e: Ctrl-C and `yes` during the apply. Check: the job ends `failed` or `canceled` as ADR 100 decision 7 says, and the state lock is free.

## 4. `auto-apply`

- [ ] 4.1 Condition: a job has a decision record of `change.planned`. Until then the server refuses `auto-apply` at the start, and the refusal names `tofu apply` with no flag. Check: `TestAutoApplyRefused`.
- [ ] 4.2 SECURITY. The request of the starter after the plan. Test: `TestAutoApplyNeedsRecord`: no record, `autoApply: false`, an open approval gate and a starter that lost `unit:run-apply` each leave the gate open. Removal test: remove each condition, and its row fails. Denial entry test: the lost action writes a denied entry.
- [ ] 4.3 E2e: `tofu apply -auto-approve` applies with no requirement, and waits in `confirmed` with an approval default.

## 5. The saved cloud plan

- [ ] 5.1 `provisional` configuration versions and `save-plan`. Check: e2e with `tofu plan -out FILE` and `tofu apply FILE`.
- [ ] 5.2 E2e: `tofu apply -auto-approve FILE`. The step records whether the CLI sends `actions/apply`. Check: the run applies only by a request or by the rule of 4.2.
- [ ] 5.3 A plan above the maximum age. Check: `is-confirmable` is false, and `actions/apply` answers 409.

## 6. The `remote` backend

- [ ] 6.1 E2e first: `tofu plan` and `tofu apply` with the `remote` backend, with the workspace setting `auto-apply` off and on.
- [ ] 6.2 `terraform-version` is the version that the pool of the unit reports. Check: a pool with no online runner gives the last reported version, and the docs name the refusal of the CLI for another version.
- [ ] 6.3 `agent-pool-id` is the ID of the pool of the unit settings, read-only. Check: a write of the attribute answers 422.

## 7. Definition of done

- [ ] 7.1 The sections of `docs/guides/remote-execution.md`. Check: an e2e test runs each command of the page as written.
- [ ] 7.2 `make check` and `make e2e` pass.
- [ ] 7.3 The usability check: a person follows the page from the setup to an apply that another person approves. The transcript is in the pull request body.

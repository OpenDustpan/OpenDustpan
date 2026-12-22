## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each row of "What the change was and what main already does" at its file and line on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [ ] 1.1 Add a failing test for the start of an apply and a destroy of an OpenTofu workspace in `pkg/dustpan/jobservice_internal_test.go`. It replaces `TestJobPlannerRefusesApplyAndDestroyWithTheOldAnswer` for OpenTofu and keeps the refusal for another tool. Check: `TestJobPlannerStartsApplyAndDestroyOfOpenTofuFailsOnMain` shows the 422 on main.
- [ ] 1.2 Add a failing service test in `pkg/job/service_test.go` for an apply job under a default of two approvers: it waits after the plan phase and is queued after two approvers. Check: `TestApplyJobWaitsForTheDefaultFailsOnMain` fails on main.
- [x] 1.3 The reconcile tests and the job store suite cover a new default, removal during a wait, and a failed read. Before the reconcile called the new port, the five original cases of `TestReconcileRechecksTheDefaultsFailsOnMain` failed.
- [x] 1.4 TestStartPlan and TestJobsAPI failed without the policy version. TestStartEntryNamesThePolicyVersionFailsOnMain in `pkg/job/service_start_internal_test.go` checks the exact version and omission for an empty version.
- [x] 1.5 SECURITY. `TestApplyStartRefusals` in `pkg/dustpan/job_apply_start_test.go` sends three requests through the HTTP handler with the server's authorizer, planner and SQLite store. A control character in the operation gives 400, an apply by a Planner gives 403 and an apply on a Pulumi stack gives 422. Each leaves the store empty. `TestStartRefusesHostileBodies/control_in_apply` in `internal/api/jobs/start_test.go` checks that the handler stops the bad operation before the service. Removing each guard in turn failed its test. The planner still refuses all applies until 2.1.
- [x] 1.6 SECURITY. `TestRecheckRejectsBadSnapshots` rejects a foreign default and a failed snapshot. `TestReconcileRechecksTheDefaultsFailsOnMain` checks one denial and no dispatch, including when the store cannot add a gate. The store suite checks the unchanged job and the denial entry.

## 2. Wiring

- [ ] 2.1 Depends on the launcher work named in the proposal ("Depends on"). The runner protocol now carries plan parts. The dispatcher still lacks the default recheck in 2.2. Lift the refusal for an apply and a destroy of an OpenTofu workspace in `pkg/dustpan/jobservice.go` (`checkPlanRequest`, `startsOnRunner`). Keep the refusal for another tool, for edits and for another executor. Check: `go test ./pkg/dustpan/...` passes.
- [x] 2.1c SECURITY. Check the change freeze and the manual lock again when a runner claims a phase that changes, in the transaction of the claim. The phase goes back to `queued` with the wait reason `frozen` or `locked`. Check: the `jobtest` cases "claim hold: ...", `TestDispatchRestartsOnlyAPlanOrHeldPhase` and `TestOperationRestart` pass on both databases.
- [x] 2.2 The reconcile checks the defaults before it dispatches a queued phase that changes the unit. The fenced store write adds or raises a gate and records the approval wait. A failed read leaves the job queued and records the refusal in the audit log. The snapshot and the authorization check precede the write transaction. A change to a default, membership or a grant can race with the write.
- [x] 2.2a Show the reason for an unreadable default in the job document. A failed recheck keeps the job queued with the wait reason `approval-defaults` (`job.WaitApprovalDefaults`). The new port method `HoldDefaults` sets the wait and appends the denied entry in one fenced transaction. A job that already shows the wait gets the entry only. A store with no `HoldDefaults` and a failed write fall back to the denied entry alone. A change to the set of eligible approvers under the same requirement name also blocks dispatch (`compatible` in `pkg/job/defaults.go`): the stored signatures name the requirement and cannot prove eligibility for the new set. Check: the `jobtest` cases "a hold ..." on SQLite and PostgreSQL, `TestReconcileRechecksTheDefaultsFailsOnMain`, `TestRecheckKeepsAShownWait`.
- [x] 2.3 Write the policy version of the decision in the audit entry of the start in `pkg/job/service_start.go`. Check: `go test ./pkg/job/...` passes.

## 3. Side effects (computed from main)

- [x] 3.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Add an e2e step in the NEW file `e2e/jobs_apply_approval_test.go` that starts an apply of an OpenTofu workspace on a runner with the real OpenTofu CLI, sets the default with `PUT /api/dustpan/v1/namespaces/{namespace}/approval-default`, shows `awaiting-approval`, approves with two principals and shows the apply. Check: the step passes.
- [ ] 4.2 Update `docs/guides/approval-rules.md` and `docs/reference/jobs-api.md` for the apply start, the wait and the recheck, and remove the lines that say that an apply is not accepted. Check: the docs commands run in an e2e step in the NEW file `e2e/jobs_apply_approval_docs_test.go`, and `make docs-lint` passes. Confirmed by: CI.
- [ ] 4.3 Run the usability check from the docs page alone and `make check` with zero findings. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).

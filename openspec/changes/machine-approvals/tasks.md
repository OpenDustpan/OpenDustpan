## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" and each cite of the design at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none. The pull request now records a retrospective check against main. There is no evidence of a check before the first test.
- [ ] 0.2 Check the start conditions: ADR 435 is on main, and `several-approval-requirements-one-change` task 5.4 is on main. Do not start before both. Check: the pull request body names the ADR number and the commit of task 5.4. Both landed on main after implementation began on their stacked commits. The original start condition was missed.

## 1. Failing tests first

- [ ] 1.1 Add `pkg/job/machine_approve_test.go` (black-box, `t.Parallel()`, table-driven) with the rows 1 to 3, 5, 6, 8 to 15, 18 and 20 to 22 of the design table. Check: `go test ./pkg/job -run TestApproveMachine` fails on main, because `checkApprover` reads no kind or credential (`pkg/job/service_approve.go:208`). The service cases are in `pkg/job/machine_test.go`. For rows 9 and 10, `TestDestroyApprovalFollowsTheFreshPolicy` calls the service directly. It checks refusal with no write when the setting is on, and authentication none with the machine audit mark when it is off. `TestDestroyApprovalWithSettingOffAllowsOnlyPersons` covers the named service and refused job and trust tokens. Row 11 needs the namespace setting `freshAuthForApprovals`. Row 22 needs approval paths for change orders and profile drafts. Track the store case separately in 1.7.
- [ ] 1.2 Add to `pkg/job/match_test.go` the rows 6, 12 and 16: a machine approval fills a slot only on a gate that holds the subject in `MachineIDs` and has no stored window, and never for the starter. Check: `go test ./pkg/job -run TestGatesStatusMachine` fails on main, because `Approval.Machine` (NEW) does not exist. `TestGatesStatusMachine` in `pkg/job/machine_test.go` tests one gate at a time. Row 12 still needs the two-gate matcher case. The service tests the resulting `For` list.
- [x] 1.3 Add a table test of the rule save for row 4 and the other bad entries of `machineIds`. Check: the test fails on main, because `Approvers` has no `MachineIDs` (`pkg/gate/rules.go:147`).
- [x] 1.4 Add a conformance case to `pkg/job/jobtest/approve.go`: a job with a gate that holds `MachineIDs` and an approval with `Machine` and `Credential` round-trips on both dialects. Check: the job store conformance suite fails on main, because `approvalBody` has no `machine` field.
- [ ] 1.5 Add to `internal/servertest/jobs_api_test.go` the test `TestMachineApprovalJobsAPI`: a named service principal approves with its access token and the job runs; an unnamed one gets 403; a body with `machine: false` is ignored. Check: the test fails on main. The test currently verifies that the job queues or dispatches. Running the job still needs proof.
- [ ] 1.6 Cover row 7. Check the creator mark in both the audit entry and the reloaded approval. Cover a token made by the starter, one made by someone else, and an unknown creator. The audit tests cover the starter and unknown cases.
- [x] 1.7 Cover row 21 in `pkg/job/jobtest/approve.go`. Force an audit append failure for a named machine. Check on SQLite and PostgreSQL that the job version, phase, state and audit count stay unchanged and no approval remains.
- [x] 1.8 Cover row 19 in `TestGatesStatusMachine`. Two distinct named machines fill two slots. Repeating one machine leaves the gate waiting.

## 2. Implementation

- [x] 2.1 `MachineIDs` on `Approvers` (`pkg/gate/rules.go:147`), the save check in the config service, `Gate.MachineIDs`, and the copy in `gatesOf` (`pkg/gate/jobgate/jobgate.go`), in the same codec change as `UserIDs` of task 5.1 of the other change. Check: task 1.3 passes.
- [x] 2.2 The kind rule in `checkApprover` (`pkg/job/service_approve.go:208`): the function of design decision 1, the `machineIds` check by gate, and the refusal of a job token, a trust token and an agent. Check: the rows of task 1.1 for kinds pass.
- [ ] 2.3 The self-approval rule for a machine as its own check, not inside the `AllowSelf` check (`pkg/job/service_approve.go:225`), in `GatesStatus` too. A token that the starter created is allowed: record the mark of ADR 435 decision 4. The check of the author of a plan waits for the record of the upload change. Check: the row 6 of tasks 1.1 and 1.2 passes.
- [ ] 2.4 The window rule: `For` of a machine approval holds only the gates with no stored window, in `checkApproval` (`pkg/job/service_approve.go:83`) after task 5.4 of the other change. The stored window decides. Check: the rows 8 to 12 pass. The per-gate rule is present. Row 11 still lacks a namespace setting to read.
- [ ] 2.5 The marks: `Approval.Machine` and `Approval.Credential`, `approvalEntry` (`pkg/job/service_approve.go:391`) with `machine` and `credential`, `Signature.Machine` and `Signature.TokenID` (`pkg/gate/record.go:91`), the codec in `internal/store/jobstore/body.go`, and the audit entry of a refusal. The SQL baselines do not change. Check: tasks 1.4 and 1.5 pass, and `git diff --stat -- internal/store/sqlite/migrations internal/store/postgres/migrations` is empty. The store derives `Machine()` from the saved credential and keeps the machine ID. The stored approval and decision record still need the token creator mark of row 7.
- [x] 2.6 The API: `approvers.machineIds` on the approval rule and approval default routes, `gates[].machineIds` and `approvals[].machine` on the job response, in `internal/api/jobs/serve.go`. Run `make generate` and `make clients-generate`. Check: `TestMachineApprovalJobsAPI` verifies the response fields, and the diff of generated files comes from the generators only.
- [x] 2.8 `HumansOnly` on `Approvers` and `Gate`, in the codec, the service and the matcher. Check: the row 23 passes at each layer.
- [x] 2.9 The save of a rule or a default refuses `machineIds` with `freshAuthSeconds`, in both directions. The error names the requirement and the fix. Check: `TestMachineAndWindowRefusedOnSave` verifies row 24 and that each refusal leaves the stored version unchanged.
- [x] 2.10 The job response and the rule response show the eligibility of each machine with its reason, and mark a rule that machines alone can satisfy. Check: `TestMachineEligibility` (NEW) passes in `internal/servertest`.
- [ ] 2.11 Track the Console work of ADR 435 decisions 5 to 7. Show who can fill each requirement and why, expose the humans-only toggle and mark rules that machines alone can satisfy.
- [x] 2.7 Not applicable: no request flow of the budget test approves a job. Text of the plan: Set the round-trip budgets of the changed request flows in the existing files `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go` and `internal/servertest/roundtrips_test.go`. Check: the budget test passes.

## 3. Security tests

- [ ] 3.1 For each guard of the layer table in the design, add the test that fails when the guard is removed, and run each one against a copy of the code with the guard removed. Check: the pull request body lists each guard, its test and the failure seen with the guard removed. The pull request records failing cases by guard, including humans only. The outer job-token gate still needs a committed approvals-route test that asserts both 403 and a denied audit entry. The handler test checks a different layer.
- [x] 3.2 Each redundant check carries the comment "Defense in depth: ..." that names the layers it does not rely on, with no ADR number. Check: `rg -n 'Defense in depth' pkg/job/service_approve.go pkg/job/machine.go pkg/job/match.go` lists each one.

## 4. Definition of done

- [ ] 4.1 Add the e2e step in `e2e/approval_rules_test.go` (or a new file when it is too large): a rule that names a service principal, a Pulumi CLI update that waits, and the approval by the service principal with its access token through `POST /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/approvals`. Check: `make e2e`.
- [ ] 4.2 In `docs/guides/approval-rules.md`: one section on `machineIds` (who may approve with a token, the conditions, and the one command to list the entries), and one section "Best practices" with example rules and the reason for each one. Each command runs in the e2e step of task 4.1. Check: `make docs-lint` passes.
- [ ] 4.3 Usability check from the docs page alone. Check: an administrator names a bot and the bot approves a job.
- [ ] 4.4 The Opus security review (rev2) is CLEAN on the exact head of each code pull request. Check: the verdict names the head sha.
- [ ] 4.5 Run `make check`. Check: zero findings.

## 5. Records

- [x] 5.1 ADR 435 and ADR 431 record the answers to the six questions. The proposal says "Open questions: none".
- [x] 5.2 Write the OpenSpec changes for the opt-in limits (ADR 435 decision 8) and for the effect of a shared change (ADR 435 decision 10). See [limit-machine-approvals](../limit-machine-approvals/proposal.md) and [shared-setting-effects](../shared-setting-effects/proposal.md). Both are drafts. Check: `make openspec-validate` passes.

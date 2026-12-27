## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add failing tests for the three job points in NEW file pkg/job/pulumi_gates_test.go. Check: `go test ./pkg/job/... -run TestChangeProposePulumiJob -count=1` fails on main
- [x] 1.2 Add failing handler tests for state.write at the update create in internal/api/pulumi/stategate_test.go (the table of the guarded routes) and in NEW file internal/api/pulumi/stategate_update_test.go. Check: `go test ./internal/api/pulumi/... -run 'StateWriteGuard|TestUpdateCreate' -count=1` fails on main
- [x] 1.3 Add failing tests for the credential and operation kind scenarios in NEW file internal/servertest/pulumi_update_gate_test.go (kinds, modes and outcomes) and NEW file pkg/dustpan/pulumi_update_gate_test.go (job tokens, and the dry run on both stores). Check: `go test ./internal/servertest -run TestPulumiUpdateCreateMeetsTheGate -count=1` and `go test ./pkg/dustpan -run TestJobTokenUpdateCreateMeetsTheGate -count=1` fail on main

- [x] 1.4 Add the tests of the change.planned evaluation in NEW file pkg/gate/changeplanned_test.go. Check: `go test ./pkg/gate/ -run ChangePlanned -count=1` passes

## 2. Implementation

- [x] 2.0 Evaluate the gates of change.planned in the gate service, in NEW file pkg/gate/changeplanned.go. Check: `go test ./pkg/gate/ -count=1` passes
- [x] 2.10 Write a decision record with the result error when the facts of change.planned cannot be built. Check: `go test ./pkg/gate/ -run WithoutFacts -count=1` passes
- [x] 2.9 Refuse a unit that joins a collection when both have an approval rule or a path set with one ID. Check: conformance cases of the store port on both stores. Do this before task 2.1.
- [x] 2.11 Ask the gates for the decision of a stored plan before the apply phase waits or starts, through the field `DecidePlan` of `job.ReconcilerConfig`. Store the decision with the plan binding. Refuse the dispatch and the claim of an apply phase with no allowing decision for its plan. Check: `go test ./pkg/job/... ./internal/store/... -run 'Job|Mem|Claim' -count=1` passes, on both stores
- [x] 2.12 Set `DecidePlan` to an adapter over the gate service. Record the credential of the start, keep each decision with its result, ask the gates one time for each plan and after an error again when 10 minutes passed, and show the decision in the job document. Check: `go test ./pkg/dustpan -run 'PlanGates|AsksTheGateService' -count=1` and `go test ./pkg/job/... -count=1` pass
- [x] 2.15 Name the gates behind the decision in the read of one job, for a caller with `namespace:read-gates` only. Check: `go test ./internal/api/jobs -run Decision -count=1` passes
- [x] 2.17 Let a person start the apply after a warn. The start is a part of the decision that it answers, so a new plan drops it. Check: `go test ./pkg/job/... ./internal/api/jobs -run "StartAfterWarn|ApplyStart|Job" -count=1` passes, on both stores
- [ ] 2.13 Turn an approval requirement of a gate into a gate of the job (scenario "New requirement waits"), and show a gate error in the approval wait with its cause. Until then the job waits with `plan-gates`. Check: an e2e step denies a stored plan
- [x] 2.16 Give the facts the source kind `trigger` for a job that starts because another unit changed. Check: `go test ./pkg/gate/... -run "SourceTrigger|Conformance" -count=1` passes
- [ ] 2.14 A job that a trigger starts runs with the credential of the server. The gates know no such credential, so the job waits: name the credential that the gates get for a schedule and for a unit that follows another one. Give the group `change` a value for a job whose input keys the server does not know, or a flag that says so. Until then each evaluation ends in an error, and the job waits. Check: a reconcile test with the real gate service dispatches an allowed plan
- [ ] 2.1 Wire the three job evaluations in pkg/job/service.go (the file with the change.propose point at line 61). When `Evaluate` returns an error that is not a `RefusalError`, no record exists: refuse the change and write the refusal to the audit log. Check: `go test ./pkg/job/... -count=1` passes, and a test of such an error finds the audit entry
- [x] 2.2 Wire state.write in the update create handler in internal/api/pulumi/stategate.go, called from `createUpdate` in internal/api/pulumi/updates.go. Move the path to the checked list in internal/api/stategate/stategate.go. The removal test and the test of the denial entry are both TestPulumiUpdateCreateMeetsTheGate. Check: `go test ./internal/api/pulumi/... ./internal/servertest -run 'StateWriteGuard|UpdateCreate' -count=1` passes
- [x] 2.3 Add e2e steps in e2e/pulumi_state_write_gate_test.go with the real Pulumi CLI that run `pulumi up`, `pulumi refresh` and `pulumi destroy` against the routes `POST /api/stacks/{namespace}/{project}/{stack}/update`, `/refresh` and `/destroy` with an access-token credential of a person, for a gate in enforce mode (403 shown by the CLI) and in evaluate mode (update runs, record written) Check: `make e2e` passes the new Pulumi enforce and evaluate steps.
- [x] 2.4 Update the docs page docs/guides/state-write-gates.md for the create of a Pulumi update. Check: `make docs-lint` passes
- [x] 2.11 Refuse a gate at state.write that compares the operation kind with `import`, in NEW file pkg/gate/cedargo/importkind.go, and say in the docs why a `pulumi import` shows as `apply` (ADR 448). Check: `go test ./pkg/gate/cedargo ./pkg/gate/gatetest -count=1` passes

## 3. Side effects (computed from main)

- [ ] 3.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 4. Definition of done

- [ ] 4.1 Check routes and authorization actions Check: The route test passes
- [ ] 4.2 Agent pre-run (human run-through in person-steps (evaluate-gates-on-pulumi-jobs 4.2)): Run the usability check Check: A developer completes the path from the docs page alone. Record the transcript in the pull request body.
- [ ] 4.3 Run the full check Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).

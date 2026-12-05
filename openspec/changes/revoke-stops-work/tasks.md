## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.
- [ ] 0.2 BLOCKED by the open questions of the proposal, by the re-written `person-delegates-dusty` and by the dependency to be written (work that carries the session or the standing approval). Check: each answer is a repository record, and each dependency is on main.

## 1. Failing tests first

Each scenario of the delta spec maps to one named test that fails on main. The package names follow the re-written `person-delegates-dusty`. Until it lands, `internal/approvalsvc` is the working name.

- [ ] 1.1 In the NEW file `internal/approvalsvc/end_test.go`, add failing tests: `TestStepAfterEndAsksWithLiveSession`, `TestStepAfterEndWithNoSessionIsDenied`, `TestReplayOfAnAllowAnswerAfterEndIsNotAllowed`, `TestStoreErrorFailsClosed`, `TestDatabaseGapAnswers503`. Check: each fails on main with a build error.
- [ ] 1.2 In the NEW file `internal/approvalsvc/hours_end_test.go`, add failing tests: `TestHoursApprovalEndsAtExpiry`, `TestHoursApprovalEndsOnRevoke`, `TestHoursApprovalOutlivesSignOutAndSessionEnd`. BLOCKED by open question 6. Check: each fails on main.
- [ ] 1.3 In the same file, add one failing test for each of the three causes of ADR 402 decision 3. Each test grants an hours approval, disables the object, checks that the next step under the approval is not allowed, and reads exactly one audit entry with the cause and the approval ID:
  - `TestHoursApprovalEndsWhenThePersonIsDisabled` (cause `person-disabled`),
  - `TestHoursApprovalEndsWhenDustyIsDisabled` (cause `agent-disabled`),
  - `TestHoursApprovalEndsWhenTheNamespaceGrantIsDisabled` (cause `grant-disabled`).
  BLOCKED by open question 6. The cause names are working names of this change until the re-written `person-delegates-dusty` fixes them. Check: each fails on main.
- [ ] 1.3a In the NEW file `internal/approvalsvc/always_end_test.go`, add failing tests for the ends of an "allow always" approval (ADR 402 decision 8). Each test grants an "allow always" approval, ends it by the cause, checks that the next step under it is not allowed, and reads exactly one audit entry with the cause and the approval ID: `TestAlwaysApprovalEndsWhenThePersonIsDisabled` (`person-disabled`), `TestAlwaysApprovalEndsWhenDustyIsDisabled` (`agent-disabled`) and `TestAlwaysApprovalEndsWhenTheNamespaceGrantIsRevoked` (`grant-revoked`). The cause names are working names of this change until the re-written `person-delegates-dusty` fixes them. Check: each fails on main.
- [ ] 1.4 In the NEW file `pkg/job/approval_end_test.go`, add failing tests: `TestRunningPhaseStopsAtTheNextCall`, `TestConfirmedPhaseFinishesByDefault`, `TestNoNewPhaseStartsAfterTheEnd`. BLOCKED by open question 1 for the setting. Check: each fails on main.
- [ ] 1.5 In the NEW file `internal/trigger/approval_end_test.go`, add failing tests: `TestTriggerOfAnEndedStandingApprovalIsDisabled`, `TestScheduleOfAnEndedStandingApprovalIsDisabled`, `TestNoJobStartsFromAnEndedStandingApproval`. Check: each fails on main.
- [ ] 1.6 In the NEW file `internal/agent/session_end_test.go`, add failing tests: `TestRunEndsWhenTheSessionEnds`, `TestFinishedToolCallStands`. BLOCKED by open question 7 for the stop reason. Check: each fails on main.
- [ ] 1.7 In the NEW file `internal/api/server/approval_end_agent_test.go`, add the failing test `TestAgentCannotEndAnApproval`, with one case each for an approval, a rule and a session. Check: it fails on main with 404.

## 2. Build

- [ ] 2.1 Run the check of RFC 139 item 8 at each agent step in the service and the handler, with no allow cache. Check: the tests of 1.1 pass, and a denial answers 403 `approval-unavailable` with the approval ID and the cause.
- [ ] 2.2 End each hours approval and each "allow always" approval in the transaction that disables the person, the agent Dusty or the namespace grant (hours approvals), or that disables the person or Dusty or revokes the namespace grant ("allow always" approvals), with one entry for each approval with the cause and the approval ID. Check: the tests of 1.2, 1.3 and 1.3a pass.
- [ ] 2.3 Add the reason `approval-ended` to triggers, schedules and scheduled changes, and disable the standing objects of an ended standing approval. BLOCKED by open question 3 for the idle and queued work. Check: the tests of 1.4 and 1.5 pass.
- [ ] 2.4 End the run of an ended session. BLOCKED by open question 7. Check: the tests of 1.6 pass.
- [ ] 2.5 Write the denial entry and each end entry in the shape of `every-step-audited`. BLOCKED by open question 4. Check: `GET /api/audit/entries` shows each end entry and each denial entry with the agent, the session, the approval ID and the cause.
- [ ] 2.6 Add the NEW error code for `approval-unavailable` to `internal/errcode` and its line in the catalog file of the re-written `person-delegates-dusty`, in the name order. Check: `go test ./internal/errcode/ -run TestNewCodesHaveTheirLine -count=1` passes.
- [ ] 2.7 SECURITY. Add the hostile tests of the layers table of `design.md`, and for each guard a test that fails when the guard is removed. Check: remove each guard in turn in a local run and see its test fail.

## 3. Side effects (computed from main)

- [ ] 3.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`) when a route or an answer changes. Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.
- [ ] 3.2 The answers of the open questions become ADRs or ADR amendments tagged "(owner, YYYY-MM-DD)", and `make adr-index` regenerates `docs/adr/INDEX.md`. This change adds no ADR itself. Check: the generators leave no diff.

## 4. Definition of done

- [ ] 4.1 Extend `e2e/audit_export_test.go` with the end cases, against the real binary over TLS on PostgreSQL: end a session, revoke an hours approval, disable the namespace grant of a second hours approval, read `GET /api/audit/entries`, and check that the next agent step is not allowed. BLOCKED by the Dusty run job. Check: the step passes in CI.
- [ ] 4.2 Extend `docs/guides/audit-log.md` with a section on the end of approvals and the exact verify command. Check: the e2e step of 4.1 runs each command as written, and `make docs-lint` passes.
- [ ] 4.3 Run the usability check of the end path from the docs page alone. Check: the person sees what stopped, what finished, and that an hours approval outlives a sign-out.
- [ ] 4.4 Run the full check suite. Check: `make check` with zero findings.

## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.
- [ ] 0.2 BLOCKED by the open question of the proposal (the hours approval, RFC 142), by the re-written `person-delegates-dusty` and by the dependency to be written (work that carries the session or the standing approval). Check: the answer is a repository record, ADR 406 is on main, and each dependency is on main.

## 1. Failing tests first

Each scenario of the delta spec maps to one named test that fails on main. The package names follow the re-written `person-delegates-dusty`. Until it lands, `internal/approvalsvc` is the working name.

- [ ] 1.1 In the NEW file `internal/approvalsvc/end_test.go`, add failing tests: `TestStepAfterEndAsksWithLiveSession`, `TestStepAfterEndWithNoSessionIsDenied`, `TestReplayOfAnAllowAnswerAfterEndIsNotAllowed`, `TestStoreErrorFailsClosed`, `TestDatabaseGapAnswers503`. Check: each fails on main with a build error.
- [ ] 1.2 In the NEW file `internal/approvalsvc/hours_end_test.go`, add failing tests: `TestHoursApprovalEndsAtExpiry`, `TestHoursApprovalEndsOnRevoke`, `TestHoursApprovalOutlivesSignOutAndSessionEnd`. BLOCKED by the open question of the proposal (RFC 142). Check: each fails on main.
- [ ] 1.3 In the same file, add one failing test for each of the three causes of ADR 402 decision 3. Each test grants an hours approval, disables the object, checks that the next step under the approval is not allowed, and reads exactly one audit entry with the cause and the approval ID:
  - `TestHoursApprovalEndsWhenThePersonIsDisabled` (cause `person-disabled`),
  - `TestHoursApprovalEndsWhenDustyIsDisabled` (cause `agent-disabled`),
  - `TestHoursApprovalEndsWhenTheNamespaceGrantIsDisabled` (cause `grant-disabled`).
  BLOCKED by the open question of the proposal (RFC 142). The cause names are working names of this change until the re-written `person-delegates-dusty` fixes them. Check: each fails on main.
- [ ] 1.3a In the NEW file `internal/approvalsvc/always_end_test.go`, add failing tests for the ends of an "allow always" approval (ADR 402 decision 8). Each test grants an "allow always" approval, ends it by the cause, checks that the next step under it is not allowed, and reads exactly one audit entry with the cause and the approval ID: `TestAlwaysApprovalEndsWhenThePersonIsDisabled` (`person-disabled`), `TestAlwaysApprovalEndsWhenDustyIsDisabled` (`agent-disabled`) and `TestAlwaysApprovalEndsWhenTheNamespaceGrantIsRevoked` (`grant-revoked`). The cause names are working names of this change until the re-written `person-delegates-dusty` fixes them. Check: each fails on main.
- [ ] 1.4 In the NEW file `pkg/job/approval_end_test.go`, add failing tests: `TestRunningPhaseStopsAtTheNextCall`, `TestConfirmedPhaseFinishesByDefault` (value `finish-confirmed`), `TestStopNowStopsAConfirmedPhase` (value `stop-now`), `TestNoNewPhaseStartsAfterTheEnd`, `TestSettingShowsEffectiveValue` and `TestUnknownSettingValueIsRefused` (400 `settings.value-invalid`, the stored value stays, and one failure entry, as the other setting routes write). Check: each fails on main.
- [ ] 1.5 In the NEW file `pkg/trigger/approval_end_test.go` (package `trigger_test`), add failing tests: `TestTriggerOfAnEndedStandingApprovalIsDisabled`, `TestScheduleOfAnEndedStandingApprovalIsDisabled`, `TestNoJobStartsFromAnEndedStandingApproval`. Check: each fails on main.
- [ ] 1.6 In the NEW file `internal/agent/session_end_test.go`, add failing tests: `TestRunEndsWhenTheSessionEnds` (stop reason `session-ended`, and the end entry names the cause of the session end), `TestFinishedToolCallStands`. Check: each fails on main.
- [ ] 1.7 In the NEW file `internal/api/server/approval_end_agent_test.go`, add the failing test `TestAgentCannotEndAnApproval`, with one case each for an approval, a rule and a session. Check: it fails on main with 404.
- [ ] 1.8 In the NEW file `internal/approvalsvc/end_at_once_test.go`, add failing tests: `TestEndCancelsQueuedWorkInTheSameTransaction`, `TestEndDisablesStandingObjectsInTheSameTransaction`, `TestSweepEndsApprovalsByTime` and `TestSweepWithStaleFenceIsRefused`. Check: each fails on main.
- [ ] 1.9 In the NEW file `internal/api/server/approval_end_fresh_test.go`, add the failing test `TestEndNeedsNoFreshSignIn`, with `freshAuthEnabled` on and off, and one case each for an approval, a rule and a session. Check: it fails on main with 404.
- [ ] 1.10 In the NEW file `pkg/trigger/denial_disable_test.go` (package `trigger_test`), add failing tests: `TestDenialDisablesTheStandingObject` (one row each for a run trigger, a drift schedule and a scheduled change; one denial entry and one disable entry; the disable entry names the server as the actor, the object, the denial entry and the reason), `TestWhyOfADisabledTriggerNamesTheDenialEntry`, `TestDisabledTriggerStartsNothing` and `TestDisableEntryWriteFailureKeepsTheStepRefused`. Check: each fails on main.

## 2. Build

- [ ] 2.1 Run the check of RFC 139 item 8 at each agent step in the service and the handler, with no allow cache. Check: the tests of 1.1 pass, and a denial answers 403 `approval-unavailable` with the approval ID and the cause.
- [ ] 2.2 End each hours approval and each "allow always" approval in the transaction that disables the person, the agent Dusty or the namespace grant (hours approvals), or that disables the person or Dusty or revokes the namespace grant ("allow always" approvals), with one entry for each approval with the cause and the approval ID. Check: the tests of 1.2, 1.3 and 1.3a pass.
- [ ] 2.3 Add the reason `approval-ended` to triggers, schedules and scheduled changes. In the end transaction, disable the standing objects and cancel the queued work and the idle runs of the object that ended. Add the fenced sweep for the ends by time. Add the installation setting with the values `finish-confirmed` (default) and `stop-now`, and show its effective value in the API. Check: the tests of 1.4, 1.5 and 1.8 pass.
- [ ] 2.4 End the run of an ended session with the NEW stop reason `session-ended`, and add `approval-ended`, `approval-unavailable` and `session-ended` to the GLOSSARY entry "Stop reason". Check: the tests of 1.6 pass, and `make docs-lint` passes.
- [ ] 2.4a Let the end routes run with no fresh step in each setting. Check: the test of 1.9 passes.
- [ ] 2.4b In the denial transaction of a step from a standing object, disable that object and write its own disable entry. The "why" answer of the object names the denial entry. Check: the tests of 1.10 pass.
- [ ] 2.5 Write the denial entry and each end entry in the shape of `every-step-audited`, one entry for each denial. Check: `GET /api/audit/entries` shows each end entry and each denial entry with the agent, the session, the approval ID and the cause.
- [ ] 2.6 Add the NEW error code for `approval-unavailable` to `internal/errcode` and its line in the catalog file of the re-written `person-delegates-dusty`, in the name order. Check: `go test ./internal/errcode/ -run TestNewCodesHaveTheirLine -count=1` passes.
- [ ] 2.7 SECURITY. Add the hostile tests of the layers table of `design.md`. For each guard, one test fails when the guard is removed, and one test reads the denial entry that the guard writes. The guards and their tests:
  - service check with no allow cache: `TestStepAfterEndWithNoSessionIsDenied` and `TestReplayOfAnAllowAnswerAfterEndIsNotAllowed`;
  - disable path: the tests of 1.3 and 1.3a;
  - HTTP handler fail-closed: `TestStoreErrorFailsClosed` and `TestDatabaseGapAnswers503`;
  - end transaction: `TestEndCancelsQueuedWorkInTheSameTransaction`;
  - sweep fence: `TestSweepWithStaleFenceIsRefused`;
  - standing object disable: `TestDenialDisablesTheStandingObject` and `TestDisabledTriggerStartsNothing`;
  - end routes, agent class `never`: `TestAgentCannotEndAnApproval`;
  - setting allowlist: `TestUnknownSettingValueIsRefused` (it reads the failure entry, not a denial entry).
  Check: remove each guard in turn in a local run and see its test fail.

## 3. Side effects (computed from main)

- [ ] 3.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`) when a route or an answer changes. Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.
- [ ] 3.2 ADR 406 (owner, 2026-12-05) records the answers of D1-1 to D1-7, in another pull request. The answer of RFC 142 becomes a repository record. This change adds no ADR itself, and it does not edit `docs/roadmap.md` (D1-7 is the PM's edit). Check: ADR 406 is on main, and `make adr-index` leaves no diff.

## 4. Definition of done

- [ ] 4.1 Extend `e2e/audit_export_test.go` with the end cases, against the real binary over TLS on PostgreSQL: end a session, revoke an hours approval, disable the namespace grant of a second hours approval, read `GET /api/audit/entries`, and check that the next agent step is not allowed. BLOCKED by the Dusty run job. Check: the step passes in CI.
- [ ] 4.2 Extend `docs/guides/audit-log.md` with a section on the end of approvals and the exact verify command. Check: the e2e step of 4.1 runs each command as written, and `make docs-lint` passes.
- [ ] 4.3 Run the usability check of the end path from the docs page alone. Check: the person sees what stopped, what was canceled, what finished, why a trigger was disabled, and that an hours approval outlives a sign-out.
- [ ] 4.4 Run the full check suite. Check: `make check` with zero findings.

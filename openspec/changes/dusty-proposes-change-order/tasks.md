## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.
- [ ] 0.2 BLOCKED by the dependency to be written (the change order package). ADR 406 answers the open questions. Check: ADR 406 is on main, and each dependency is on main.

## 1. Failing tests

- [ ] 1.1 In the NEW file `internal/agent/propose_test.go`, add failing tests: `TestDustyDraftNamesPersonAgentSessionAndApproval`, `TestDustyDraftAfterSessionEndIsRefused`, `TestDustyDraftDeniedByARuleIsRefused`, `TestDustyDraftOnceForOneKey`, `TestDustyDraftWithNoReachOnOneUnitIsRefused` (403 `access.denied` and one denial entry), `TestDustyDraftFailsClosedOnAuditWrite` (503 `audit.entry-write-unavailable`, no row) and `TestDraftOutlivesItsSession`. Check: each fails on main.
- [ ] 1.1a In the NEW file `pkg/changeorder/draft_state_test.go` (the package comes from the change order work, a dependency to be written), add failing tests: `TestReviewRuleIgnoresADraft`, `TestApprovalOfADraftIsRefused`, `TestApplyOfADraftIsRefused`, `TestGateIgnoresADraft`, `TestReadShowsTheDraftState` and `TestListShowsTheDraftState`. Each refusal test also reads its denial entry. Check: each fails on main.
- [ ] 1.2 Add the line of the NEW error code `audit.entry-write-unavailable` (503) in its place in the name order of the catalog file, and its row in `docs/reference/tool-neutral-error-codes.md`, section "Audit API". Add the NEW action `changeorder:draft` to the action catalog. Check: `go test ./internal/errcode/ -run TestNewCodesHaveTheirLine -count=1` passes.

## 2. Build

- [ ] 2.1 Write the draft as a change order in the state `draft`, with the check order of RFC 139 item 8, the action `changeorder:draft`, the reach of the person on each unit and the audit entry in the same transaction. Check: the tests of 1.1 pass.
- [ ] 2.1a Make each reader of change orders for review rules, approvals, applies and gates name the states that it reads, and leave out `draft`. Return the state in the list and read routes. Check: the tests of 1.1a pass.
- [ ] 2.2 SECURITY. Add the hostile tests of the layers table of `design.md`. For each guard, one test fails when the guard is removed, and one test reads the denial entry that the guard writes. The guards and their tests:
  - check order and reach: `TestDustyDraftDeniedByARuleIsRefused` and `TestDustyDraftWithNoReachOnOneUnitIsRefused`;
  - session end: `TestDustyDraftAfterSessionEndIsRefused`;
  - one row for each key: `TestDustyDraftOnceForOneKey`;
  - readers of change orders: the four reader tests of 1.1a;
  - audit write: `TestDustyDraftFailsClosedOnAuditWrite`.
  Check: remove each guard in turn in a local run and see its test fail.

## 3. Side effects (computed from main)

- [ ] 3.1 Regenerate `internal/api/apidesc/openapi.json` and the clients when a route or an answer changes. Never edit a generated file by hand. Check: the generators leave no diff.

## 4. Definition of done

- [ ] 4.1 Add an e2e step for the draft in the NEW file `e2e/dusty_draft_test.go`. Check: the step passes in CI. BLOCKED by the Dusty run job.
- [ ] 4.2 Write the guide in the NEW file `docs/guides/dusty-draft.md` and check the user path from the page alone. Check: `make docs-lint` passes.
- [ ] 4.3 Run the full check suite. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).

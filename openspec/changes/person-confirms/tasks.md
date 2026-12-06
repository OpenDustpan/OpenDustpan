## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.
- [ ] 0.2 BLOCKED by the dependency to be written (the change order package) and by `dusty-proposes-change-order`. ADR 406 answered the open questions; it is open in another pull request. Check: ADR 406 and the dependencies are on main.

## 1. Failing tests first

- [ ] 1.1 In the NEW file `pkg/access/change_order_confirm_test.go`, add `TestAgentConfirmRefused`: an agent confirms in a Dusty session, under an approval and with its own token. Each gets 403 `access.denied` and one denial entry. Check: it fails on main.
- [ ] 1.2 In the same file, add `TestSessionPersonIsAuthorUnderTwoPersonRule`: the person of the Dusty session confirms and then approves under `authorMayApprove` false and true. The confirm writes no approval entry. Add the row "a confirmer who is not the author confirms and then approves" under `authorMayApprove` false: the confirm succeeds, the approval succeeds, and the test reads two audit entries, one for the confirm and one for the approval (owner, 2026-12-05). Check: it fails on main.
- [ ] 1.3 In the same file, add `TestConfirmNeedsFreshStepWhenEnabled`: with `freshAuthEnabled` on, a confirm with an access token is refused with `mfa.fresh-step-required`, and with the setting off it passes. Check: it fails on main.
- [ ] 1.4 In the same file, add `TestEndedSessionKeepsAuthor`: end the Dusty session after the draft, confirm the draft, and check that the confirm succeeds and the author stays. Check: it fails on main.
- [ ] 1.5 In the same file, add `TestConfirmNeedsActionAndReachOnEachUnit`: a confirm without `changeorder:confirm`, and a confirm with no reach on one unit of three. Each gets 403 `access.denied`, one denial entry, and the state stays `draft`. Check: it fails on main.
- [ ] 1.6 In the same file, add `TestConfirmOnlyFromDraft`: confirm a change order that is not in the state `draft`. Check: it is refused, changes nothing, and fails on main.
- [ ] 1.7 In the same file, add `TestConfirmFailsClosedOnAuditWrite`: fail the audit write. Check: the answer is 503 `audit.entry-write-unavailable`, the state stays `draft`, and the test fails on main.
- [ ] 1.8 In the existing file `internal/api/audit/audit_test.go`, add `TestListEntriesFiltersOnObjectID` (one row for each case): a valid `objectID`, a malformed value and two values. Check: it fails on main.

## 2. Build

- [ ] 2.1 Build the confirm and its audit entry in one transaction: the action `changeorder:confirm`, the reach on each unit, the move out of `draft`, and the 503 on a failed entry write. Check: the tests of 1.1 to 1.7 pass.
- [ ] 2.1a Add the NEW query parameter `objectID` to `GET /api/audit/entries`, with the ID format check at the boundary. Check: the test of 1.8 passes.
- [ ] 2.2 SECURITY. Add the hostile tests of the layers table of `design.md`, and for each guard a test that fails when the guard is removed. The guards: the agent refusal (1.1), the fresh step (1.3), the action and the reach on each unit (1.5), the state `draft` (1.6), the audit write (1.7) and the `objectID` check (1.8). Check: remove each guard in turn in a local run and see its test fail.
- [ ] 2.3 Extend `docs/guides/approval-rules.md` with a confirm section. Check: `make docs-lint` passes, and the e2e step runs each command as written.

## 3. Side effects (computed from main)

- [ ] 3.1 Regenerate `internal/api/apidesc/openapi.json` and the clients when a route or an answer changes. Never edit a generated file by hand. Check: the generators leave no diff.
- [ ] 3.2 Add the line of the NEW error code `audit.entry-write-unavailable` (503) in its place in the name order of the catalog file, if `dusty-proposes-change-order` did not add it first. Add the action `changeorder:confirm` to the action catalog. Check: `go test ./internal/errcode/ -run TestNewCodesHaveTheirLine -count=1` passes.

## 4. Definition of done

- [ ] 4.1 In the NEW file `e2e/change_order_confirm_test.go`, confirm a draft with a console session, then read `GET /api/audit/entries?objectID=<change order ID>` and check that the confirm entry comes before any apply entry. Check: the step passes in CI. BLOCKED by the change order package.
- [ ] 4.2 In the existing file `e2e/approval_rules_test.go`, add the step that sets `authorMayApprove` false and checks that the person of the Dusty session is refused as second approver. Check: the step passes in CI.
- [ ] 4.3 Agent pre-run (human run-through in person-steps (person-confirms 4.3)): Run the usability check of the confirm path. Check: the persona completes the confirm from the docs page alone and each error names the one command that helps. Record the transcript in the pull request body.
- [ ] 4.4 Run the full check suite. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).

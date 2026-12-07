## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.
- [ ] 0.2 BLOCKED by the dependency to be written (the change order package). ADR 406 answers the open questions. Check: ADR 406 is on main, and each dependency is on main.

## 1. Failing tests

- [ ] 1.1 In the NEW file `internal/agent/propose_test.go`, add failing tests: `TestDustyDraftNamesPersonAgentSessionAndApproval`, `TestDustyDraftAfterSessionEndIsRefused`, `TestDustyDraftDeniedByARuleIsRefused`, `TestDustyDraftOnceForOneKey`, `TestDustyDraftWithNoReachOnOneUnitIsRefused` (403 `access.denied` and one denial entry), `TestDustyDraftFailsClosedOnAuditWrite` (503 `audit.entry-write-unavailable`, no row) and `TestDraftOutlivesItsSession`. Check: each fails on main.
- [ ] 1.1a In the NEW file `pkg/changeorder/draft_state_test.go` (the package comes from the change order work, a dependency to be written), add failing tests. Check: each fails on main.
  - Query readers, one test each: `TestReviewRuleIgnoresADraft`, `TestGateIgnoresADraft`, `TestMergeQueueIgnoresADraft`, `TestScheduleIgnoresADraft`, `TestOpenChangeOrderLimitIgnoresADraft` and `TestDependencyOrderIgnoresADraft`.
  - By-ID paths, one test each: `TestApprovalOfADraftIsRefused`, `TestVerdictOnADraftIsRefused`, `TestSignatureOnADraftIsRefused`, `TestPlanJobOfADraftIsRefused`, `TestApplyOfADraftIsRefused`, `TestJobRequestForADraftIsRefused`, `TestMergeQueueEntryOfADraftIsRefused` and `TestScheduleOfADraftIsRefused`. Each test is a table with one hostile row for each layer: the port adapter, the service with a fake adapter that skips its check, and the HTTP handler with a fake service that skips its check. Each row checks 403 `access.denied` (the adapter row checks the refusal), no change, and one denial entry at the service and the handler. Each test also has a row for a caller with no read on the change order: the caller gets the existing denial (404 or 403), not the draft refusal, because the state check runs after the authorization check.
  - Path class: `TestByIDLoadRefusesAnUnknownPathClass`, a table at the port adapter with a zero path class row and an unknown path class row. Each row checks the refusal and no change order.
  - Routes: `TestReadShowsTheDraftState` and `TestListShowsTheDraftState`.
- [ ] 1.2 Add the line of the NEW error code `audit.entry-write-unavailable` (503) in its place in the name order of the catalog file, and its row in `docs/reference/tool-neutral-error-codes.md`, section "Audit API". The catalog file is `internal/errcode/catalog_audit.go`. Add the golden line of the code to `internal/errcode/testdata/catalog/audit.txt`. Add the NEW action `changeorder:draft` to the action catalog: the constant and the entry in `Actions` in `pkg/identity/identity.go`. Increase `catalogCount` by 1 in `pkg/identity/actions_test.go`. Give the action a family in the family table of `pkg/access/access.go`, or list it in `unclassifiedActions` in `pkg/access/access_test.go`. Check: `go test ./internal/errcode/ -run TestNewCodesHaveTheirLine -count=1` passes. `go test ./pkg/identity ./pkg/access -count=1` passes.

## 2. Build

- [ ] 2.1 Write the draft as a change order in the state `draft`, with the check order of RFC 139 item 8, the action `changeorder:draft`, the reach of the person on each unit and the audit entry in the same transaction. Check: the tests of 1.1 pass.
- [ ] 2.1a Make each query reader name the states that it reads, and leave out `draft`. Make the by-ID load of each path that is not a draft route refuse `draft` in the port adapter, the service and the HTTP handler. Give each redundant state check a defense-in-depth comment that names the other two layers. Return the state in the list and read routes. Check: the tests of 1.1a pass.
- [ ] 2.2 SECURITY. Add the hostile tests of the layers table of `design.md`. For each guard, one test fails when the guard is removed, and one test reads the denial entry that the guard writes. The guards and their tests:
  - check order and reach: `TestDustyDraftDeniedByARuleIsRefused` and `TestDustyDraftWithNoReachOnOneUnitIsRefused`;
  - session end: `TestDustyDraftAfterSessionEndIsRefused`;
  - one row for each key: `TestDustyDraftOnceForOneKey`;
  - query readers of change orders: the six query reader tests of 1.1a;
  - draft state at the port adapter: the adapter rows of the eight by-ID tests of 1.1a. Mutant: remove the state check from the port adapter, and see each adapter row fail;
  - path class at the port adapter: `TestByIDLoadRefusesAnUnknownPathClass`. Mutant: let the adapter accept a zero path class, and see the row fail;
  - order of the checks: the no-read rows of the eight by-ID tests of 1.1a. Mutant: move the state check before the authorization check, and see each no-read row fail;
  - draft state at the service: the service rows of the eight by-ID tests of 1.1a. Mutant: remove the state check from the service;
  - draft state at the HTTP handler: the handler rows of the eight by-ID tests of 1.1a. Mutant: remove the state check from the handler;
  - audit write: `TestDustyDraftFailsClosedOnAuditWrite`.
  Check: remove each guard in turn in a local run and see its test fail.

## 3. Side effects (computed from main)

- [ ] 3.1 Regenerate `internal/api/apidesc/openapi.json` and the clients when a route or an answer changes. The NEW code of task 1.2 changes the `ErrorCode` enum. Regenerate `internal/api/apidesc/openapi.json` with `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`. Then regenerate `internal/clientgen/golang/testdata/golden/models.go.golden` with `go test ./internal/clientgen/golang -run TestRenderGolden -update`. Never edit a generated file by hand. Check: the generators leave no diff.

## 4. Definition of done

- [ ] 4.1 Add an e2e step for the draft in the NEW file `e2e/dusty_draft_test.go`. Check: the step passes in CI. BLOCKED by the Dusty run job.
- [ ] 4.2 Write the guide in the NEW file `docs/guides/dusty-draft.md` and check the user path from the page alone. Check: `make docs-lint` passes.
- [ ] 4.3 Run the full check suite. Check: `make check` with zero findings. Confirmed by: CI (the agent runs the fast checks only).

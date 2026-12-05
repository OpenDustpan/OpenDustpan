## 0. Confirm against the code first

- [ ] 0.1 Confirm that `ephemeral-units`, `start-plan-on-push-review` and `report-plans-on-review-request` are on main, with `StartForReviewRequest` and `End` in internal/ephemeral. Check: the pull request body names the merge commit of each change.
- [ ] 0.2 Read (read only) `pkg/reviewrequest/ports.go`, (read only) `pkg/forge/forge.go` and (read only) `pkg/trigger/dispatcher.go` on the current main, and record each difference from the design in the pull request body. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Write the conformance suite `pkg/reviewunit/reviewunittest` (NEW): write and list the link record, the fence, the audit entry in the same transaction, the limit of 20. Check: the suite fails on main.
- [ ] 1.2 Write a table test of `reviewunit.SameRepository` in `pkg/reviewunit/reviewunit_test.go` (NEW): same ID, other ID, empty IDs. Check: the test fails on main.
- [ ] 1.3 Write service tests in `internal/reviewunitsvc/service_test.go` (NEW): open starts one unit of the origin `review-request` at the head SHA; setting off; fork; forge read fails; limit; name taken; push records the head SHA and starts a plan; close and merge call `End` with the reason. Check: `go test ./internal/reviewunitsvc/` fails on main.
- [ ] 1.4 Write hostile tests of the setting `reviewUnits` at the service and the handler: `enabled` with no `afterDestroy` gets 422; a `timeToLive` past `ephemeralTimeToLive` gets 422; no runner pool gets 409 `runner.pool-required`; a caller without `namespace:manage` gets the existing denial. Check: `go test ./internal/reviewunitsvc/ ./internal/api/settings/ -run TestReviewUnitsSetting` fails on main.
- [ ] 1.5 Write hostile tests of decision 6, in each mode: in the mode `apply`, the plan reads the sandbox profile and no entry of the source unit; in plan-only mode, it reads the source unit. The plan opens no write entry, no entry with no access and no unflagged read entry, and opens nothing under `reviewRequestPlans.profiles` `none`. Check: `go test ./internal/reviewunitsvc/ -run TestReviewUnitPlanEntries` fails on main.
- [ ] 1.6 Write hostile tests of the mode at the service and the handler. No `sandboxProfile` gives `plan-only` with `no-sandbox-profile`. A profile with no flagged write entry gives `plan-only` with `no-flagged-write-entry`. The server refuses a name, an unknown ID, an ID of another namespace and an ID without `profile:read`, each with the same 422 and the same body, and stores nothing. The setting read and the summary comment show the mode and the reason. Check: `go test ./internal/reviewunitsvc/ ./internal/api/settings/ -run TestReviewUnitsMode` fails on main.
- [ ] 1.7 Write hostile tests of decision 7 at the service and the open. The apply opens only flagged write entries of the sandbox profile. It opens no unflagged write entry, no entry with no access, no preview-flagged read entry and no entry of the source unit. The apply waits for a preview approval when the diff needs one. A new profile revision gives `profile-changed`. Between the plan and the apply, a switched profile gives `sandbox-profile-changed`, a cleared profile and a lost flagged write entry give `mode-changed`, and a setting turned off gives `review-units-disabled`; each exports nothing and writes a denial audit entry. The plan record stores the profile ID and the revision ID. In the mode `apply`, an unflagged read entry of the sandbox profile opens in the plan only after a valid preview approval of the head SHA. A removed entry or flag gives `apply-entry-removed`. A preview approval of an older SHA does not start the apply of a new head. A flag claimed in a branch file or a job input opens nothing. A failed profile read opens nothing and writes a denial audit entry. Check: `go test ./internal/reviewunitsvc/ -run TestReviewUnitApplyEntries` fails on main.

## 2. Build

- [ ] 2.1 Add `pkg/reviewunit` with the link record, the errors and the port, the table in the baseline of each dialect and the SQL adapters. Check: `go test ./pkg/reviewunit/... ./internal/store/...` passes for the new suite.
- [ ] 2.2 Add `internal/reviewunitsvc` and wire it to the forge events, `StartForReviewRequest`, `End` and the job service. Compute the mode at each push. Store the mode, the reason, the sandbox profile ID and the profile revision ID with the plan. Start the apply in the mode `apply`. Check: the tests of 1.3, 1.5, 1.6 and 1.7 pass.
- [ ] 2.3 Add the routes `GET /api/dustpan/v1/namespaces/{namespace}/review-units` and `GET/PUT /api/dustpan/v1/namespaces/{namespace}/settings/review-units`, with their actions and audit entries. Check: the tests of 1.4 pass.

## 3. Side effects

- [ ] 3.1 Add the line of the review unit to the summary comment of the review request, with the mode and the reason of plan-only. Check: the report test shows the line in each mode.
- [ ] 3.2 Regenerate the API description and the clients. Check: `make clients-check` passes.

## 4. Definition of done

- [ ] 4.1 Add an e2e step on the fake forge in `e2e/review_units_test.go` (NEW): open, push in plan-only mode with its reason, push with a flagged write entry that applies, close, merge, and a fork that starts nothing. Check: the e2e step passes.
- [ ] 4.2 Write the NEW docs page `docs/guides/review-units.md`, run the usability check and run make check. Check: `make docs-lint` passes and make check reports zero findings in CI.

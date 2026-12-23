## 1. Protocol and server

- [x] 1.1 Add `applyPath` to `protocol.Plan` and fill it in the assignment. Check: `TestAssignmentNamesThePlanToApply` on SQLite and PostgreSQL, `TestApplyPathTakesTheOneDeclaredOutput`.
- [x] 1.2 Give the path rule of a declared output one function, `job.ValidOutputPath`. Check: `TestValidOutputPath`.

## 2. Launcher

- [x] 2.1 Stream a part from and to a file in the transport, with a limit and a timeout. Check: `TestTransportUploads`, `TestTransportDownloads`.
- [x] 2.2 Sign the plan calls of the session. Check: `TestPlanPartCallsAreSigned`, `TestPlanPartCallsRefuseHostileValues`, `TestPlanAnswersKeepTheirSentinel`.
- [x] 2.3 Upload and commit the outputs of a plan phase. Check: `TestPlanPhaseStoresItsPlan`, `TestPlanPhaseFailsWithoutAStoredPlan`, `TestHostileOutputsFailClosed`.
- [x] 2.4 Write and check the plan of an apply phase before each step. Check: `TestApplyPhaseGetsTheStoredPlan`, `TestApplyPhaseRefusesAnotherPlan`, `TestAChangedPlanStopsTheNextStep`, `TestNoApplyAfterTheClaimEnds`, `TestInterruptibleGivesTheEventBack`, `TestAClaimLostBeforeThePlanReadStartsNothing`, `TestNoStartAfterTheLastCheck`, `TestALostClaimEndsARunningApply`.
- [x] 2.5 Open the file as the step user through the step child. Check: `TestStepChildFileRefuses`, `TestStepChildFileChecksTheOwner`, `TestReceiveFileRefuses`, `TestCheckPlanFileRefuses`, and the `TestStepUser*Plan*` tests as user 0.
- [x] 2.6 Show for each guard a test that fails when the guard is removed. Check: the table in the pull request body.

## 3. End to end and docs

- [x] 3.1 Run both phases of a job with the real launcher and the real OpenTofu CLI. Check: `E2E_SERVER=binary`, `TestLauncherAppliesTheStoredPlan` on SQLite and PostgreSQL.
- [x] 3.2 Update `docs/reference/launcher.md` and `docs/reference/runner-api.md`. Check: `make docs-lint`.
- [x] 3.3 Usability check: read the section "The plan of a job" and find the plan of a job and the cause of each refusal in its log. Check: the pull request body records where the path costs time.
- [x] 3.4 `make check` passes. Confirmed by: CI.

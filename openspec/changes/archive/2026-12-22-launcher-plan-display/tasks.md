## 1. Server

- [x] 1.1 Let an output name a program, in the domain, the job body and the assignment. Check: `TestValidateSteps`, `TestBodyRoundTrip`, `TestAssignmentHoldsTheProgramOfAnOutput`.
- [x] 1.2 Declare `plan-display` in the plan step of an OpenTofu job. Check: `TestOperationSteps`.

## 2. Launcher

- [x] 2.1 Run the program, keep its output and store it. Check: `TestAProgramWritesTheReadablePlan`, `TestAProgramGetsNoCredentials`, `TestKeptOutputHasNoName`.
- [x] 2.2 Fail closed without a complete output. Check: `TestAFailedProgramStoresNoPlan`, `TestKeptOutputKnowsItsEnd`, `TestKeepOutputRefusesAnIncompleteOutput`, `TestACancelEndsTheProgram`.
- [x] 2.3 Refuse a hostile program. Check: `TestValidOutputProgram`, `TestHostileOutputsFailClosed`.
- [x] 2.4 Show for each guard a test that fails when the guard is removed. Check: the table in the pull request body.

## 3. End to end and docs

- [x] 3.1 Store the readable plan with the real launcher and the real OpenTofu CLI. Check: `E2E_SERVER=binary`, `TestLauncherAppliesTheStoredPlan` on SQLite and PostgreSQL.
- [x] 3.2 Update `docs/reference/launcher.md`. Check: `make docs-lint`.
- [x] 3.3 Usability check: read the section "The plan of a job" and find the program and the cause of a refusal in the log. Check: the pull request body.

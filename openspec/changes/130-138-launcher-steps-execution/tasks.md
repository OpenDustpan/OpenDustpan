## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Add failing hostile step tests for bounds and bad program form. Check: TestLauncherRefusesShellArgs in pkg/launcher/run/run_test.go fails on main.
- [ ] 1.2 Add failing tests for ReportExit (NEW), duplicate report, wrong claim, signal kill, and stream resume in pkg/launcher/run/run_test.go. The restart test reads the step state file from the NEW file pkg/launcher/run/stepstate.go. Check: TestLauncherReportExitAfterRestart fails on main.

- [ ] 1.3 SECURITY. Add a failing hostile test TestLauncherDeniesTokenFromOtherClaim in the existing file pkg/launcher/run/run_test.go. It sends a handoff token from another claim straight to open, stream and exit. Check: the test fails on main and expects denial with code claim-lost and status 409.
- [ ] 1.4 SECURITY. Add a failing hostile test TestLauncherFailsClosedOnBadProgram in the existing file pkg/launcher/run/run_test.go. It sends a program that is neither a bare name nor a clean absolute path straight to the check. Check: the test fails on main and expects denial plus an audit entry with claim and step.

## 2. Build

- [ ] 2.1 Build the NEW command `opendustpan job steps validate` for local file checks with machine-readable errors in the NEW file cmd/opendustpan/job_steps_validate.go. Add one row for it in commandTable in the existing file cmd/opendustpan/commands.go. Map its step-invalid refusal to exit code 2 in the existing file cmd/opendustpan/main.go. Add the usage line `opendustpan job steps validate <file>` in the Operate group, after `opendustpan store check`, in the usage text of the existing file internal/cli/client/client.go, and add `job steps validate` after `store check` in the Operate group of TestUsageGroupsByIntent in the existing file cmd/opendustpan/help_test.go. Add one row for the command in the client flags table of the existing file internal/cli/reference.go, and regenerate the existing file docs/reference/configuration.md with `go test ./internal/cli/ -run TestConfigurationReference -update`. Check: `opendustpan job steps validate steps.json` exits 0 on a good file and 2 with code launcher.step-invalid on a bad file, with no server call.
- [ ] 2.2 Wire checked StartStep (NEW), streaming, and ReportExit (NEW) through ANY /runner/v1 with handoff token at open, stream, and exit. Write the launcher side in the existing file pkg/launcher/run/step.go: extend it in place with the NEW behavior. Keep the route declaration and its adapter in the files that main has for ANY /runner/v1. Check: Assignment from route ANY /runner/v1 with credential kind handoff token starts a step with StartStep and no shell under a claim, streams ordered chunks, and ReportExit stores one code.
- [ ] 2.3 SECURITY. Build the authorize layer in the existing file pkg/launcher/run/step.go. It checks that the handoff token owns the claim at open, stream and exit. Check: TestLauncherDeniesTokenFromOtherClaim in pkg/launcher/run/run_test.go passes and a token from another claim gets claim-lost with status 409.
- [ ] 2.4 SECURITY. Build the fail-closed layer in the existing file pkg/launcher/run/step.go. It denies on an unknown program form or a check error and writes an audit entry with claim and step. Check: TestLauncherFailsClosedOnBadProgram in pkg/launcher/run/run_test.go passes.
- [ ] 2.5 Add the line of each NEW error code (the code and its arguments, as `TestNewCodesHaveTheirLine` prints it) in its place in the name order: `launcher.step-invalid` in the NEW file `internal/errcode/testdata/catalog/launcher.txt`. Declare the code in the NEW file internal/errcode/catalog_launcher.go with `launcherSpecs`, and add the line `launcherSpecs,` to the list in the existing file internal/errcode/catalog.go. No route: the test reads the catalog only. Check: `go test ./internal/errcode/ -run TestNewCodesHaveTheirLine -count=1` passes.
- [ ] 2.6 Build the durable local step state store in the NEW file pkg/launcher/run/stepstate.go and wire it in the existing file pkg/launcher/run/run.go: add the `steps` field and the Config.StepState field, and open the store in Run before the first step. Check: TestLauncherReportExitAfterRestart in pkg/launcher/run/run_test.go passes: after a restart the launcher starts no step twice and reports the stored exit once.

## 3. Side effects (computed from main)

- [x] 3.1 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. Definition of done

- [ ] 4.1 Write the docs page for step rules and the validate command in the NEW file docs/guides/launcher-steps.md. Check: Docs page for step rules and the validate command runs each command as written. `make docs-lint` passes on each edited guide.
- [ ] 4.2 Run e2e step with real launcher, usability check, and full checks. Check: E2E job on route ANY /runner/v1 with credential kind handoff token runs a real launcher step with no shell, streams logs, and reports one exit; persona completes path from docs page; `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).

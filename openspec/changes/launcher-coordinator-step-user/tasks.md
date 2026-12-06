## 0. Gates

- [ ] 0.1 Gate. Do not start a task until the proposal says "Open questions: none". Check: the section "Open questions" of `proposal.md` reads "Open questions: none".
- [ ] 0.2 Gate. `launcher-step-user` is merged. Check: `git grep -n 'step-uid' origin/main -- pkg/launcher/launcher.go` gives output.
- [ ] 0.3 Read each fact of the evidence under "Why" again on the current main. Check: each `git grep` of the proposal gives the same output, or the PR body gives the new output.

## 1. Failing tests first

- [ ] 1.1 SECURITY. Add `TestCheckStepUserRefuses` to the existing file pkg/runner/coordinator_test.go. Rows: `kubernetes` and `process` with `3000:3000`; an unknown isolation; `gvisor` with `0:3000` and `3000:0`. Each expects `ErrInvalid` and the reason of the design. Rows `0:0` on each kind and `3000:3000` on `firecracker` and `gvisor` expect no error. Removal test: remove the isolation allowlist, and the row `kubernetes` passes. Check: the test fails on main.
- [ ] 1.2 SECURITY. Add `TestCommandWritesTheStepUser` to the existing file pkg/launcher/launcher_test.go. Rows: `3000:3000`, `4294967295:1` and a zero value. Each row builds the command line with `launcher.Command`, parses it with `launcher.Parse` and compares `Args.StepUser`. Removal test: remove the write of `--step-gid`, and the row `3000:3000` fails with `ErrUsage`. Check: the test fails on main.
- [ ] 1.3 SECURITY. Add `TestCheckSandboxSpecRefuses` to the existing file pkg/launcher/launcher_test.go. Rows: spec `3000:3000` with flags `0:3000`; flags with a zero spec; a spec with no flags; `kubernetes` with matching values; `Args` that `launcher.Parse` refuses. Each expects `runner.ErrInvalid`, given straight to the check. Removal test: remove the compare, and the first row passes. Check: the test fails on main.
- [ ] 1.4 SECURITY. Add `TestCoordinatorRefusesAStepUserMismatch` to the existing file internal/runnerproxysvc/coordinator_test.go, with the existing `fakeSandbox`. A claim with a mismatch expects `ErrClaimFailed`, no call of `fakeSandbox.Start` and one blocked line with reason `start-failed`. A row with matching values on `gvisor` expects one call. Removal test: remove the call of the check, and `Start` of the fake runs. Denial record: the blocked line (Q3). Check: the test fails on main.

## 2. Build

- [ ] 2.1 Add `StepUID` and `StepGID` to `runner.SandboxSpec` and add `runner.CheckStepUser` in the existing file pkg/runner/coordinator.go. Fill the two fields in the literals of internal/runnerproxysvc/coordinator_test.go. Check: 1.1 passes.
- [ ] 2.2 In the existing file pkg/launcher/launcher.go, make `Command` write `--step-uid` and `--step-gid`, and add `CheckSandboxSpec`. Give the check a defense-in-depth comment that names the launcher `Parse` and `newStepIdentity` as the other layers. Use `ExitUsage` and `ExitSandbox` only. Add no exit code. Check: 1.2 and 1.3 pass.
- [ ] 2.3 In the existing file internal/runnerproxysvc/coordinator.go, call `launcher.CheckSandboxSpec` in `startSandbox` before `Sandbox.Start`, with a defense-in-depth comment. Check: 1.4 passes, and `go test ./internal/runnerproxysvc/ ./pkg/runner/ ./pkg/launcher/` passes.

## 3. E2e and docs

- [ ] 3.1 Add the e2e step `TestCoordinatorStepUser` in the NEW file e2e/coordinator_step_user_test.go. It joins a fake runner of the isolation `gvisor` (like `e2e/launcher.go` `JoinFakeRunner`), and starts the real launcher binary through `runnerproxysvc.Coordinator` with a sandbox of the harness. The spec has `3000:3000` and the command line of `launcher.Command`. It asserts the launcher log line `steps run as the step user 3000:3000.` and `runAs` in the job API. A second claim with a mismatch asserts no launcher start and the blocked line `start-failed`. The test skips with the reason when the host cannot give `CAP_SETUID` and `CAP_SETGID`. Check: `make e2e` with `-run TestCoordinatorStepUser` passes in CI.
- [ ] 3.2 Add the section "The step user of a machine runner" to docs/guides/runner-step-user.md. It says that only `firecracker` and `gvisor` take a step user, gives the two refusals of the coordinator with their one command, and the `curl` command that reads `runAs`. Check: `make docs-lint` reports nothing, and each command on the page runs in a test.
- [ ] 3.3 Usability check: a runner operator follows the section alone. Check: the PR body records where the path costs time.
- [ ] 3.4 `make check` with zero findings. Check: the output in the PR body.

## 4. Follow-up

- [ ] 4.1 After Q1, file the follow-up in `OpenDustpan/dustpan-runner`: the setting of the step user, `runner.CheckStepUser` at the start, a log line with the effective value, and the fill of `SandboxSpec`. Check: the PR body links the follow-up.

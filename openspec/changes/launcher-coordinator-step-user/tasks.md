## 0. Gates

- [ ] 0.1 Gate. Do not start a task until the proposal says "Open questions: none". Check: the section "Open questions" of `proposal.md` reads "Open questions: none".
- [ ] 0.2 Gate. The revised `launcher-step-user` (PR #4817) is on main: its capability rule and task 3.8 (the kill path). It has no `fchown` and no `CAP_CHOWN`. This gate names no other change. Check: `git grep -n 'step-uid' origin/main -- pkg/launcher/launcher.go` gives output; `git grep -n 'func CheckLauncherCapabilities' origin/main -- pkg/runner` gives one line; `git grep -n 'ErrStepUserNoKillPath' origin/main -- '*.go'` gives no output; `git grep -n -E 'Fchown|CAP_CHOWN' origin/main -- pkg/launcher cmd/dustpan-launcher` gives no output.
- [ ] 0.3 Read each fact of the evidence under "Why" again on the current main. Then confirm that `launcher-step-user` updated each place that the no-step-user drop of the mode `run` changes. If a place is not updated, update it in this change:
  - cmd/dustpan-launcher/binary_test.go: `runArgs` (:78 at f51f8c472) and the rows at :96-98 and :108-113.
  - pkg/launcher/run/helpers_test.go:400 (`wantExit`).
  - docs/reference/launcher.md:19-20, the rows of the modes `run` and `copy`: the rule is for `run` only, and `copy` and the helpers are out of scope.
  - The process and the Kubernetes coordinators of `OpenDustpan/dustpan-runner`: they start the launcher in the mode `run`. This is a follow-up issue in that repository (task 5.1).
  Check: each `git grep` of the proposal gives the same output, or the PR body gives the new output, and the PR body lists each place with its state.
- [ ] 0.4 Struct-field preflight for `job.Phase.Refusals`: 32 files have a `job.Phase{` literal at f51f8c472. A field PR adds the field and runs the fillfield rewrite of the spec compiler, also with `-tags e2e`. Then this change drops those files from its touches. Check: `git grep -n 'Refusals int' origin/main -- pkg/job/job.go` gives one line.

## 1. Failing tests first

BLOCKED by launcher-step-user (task 3.8).

- [ ] 1.1 SECURITY. Add `TestCheckStepUserRefuses` to the existing file pkg/runner/coordinator_test.go. Rows: `kubernetes` and `process` with `3000:3000`; an unknown isolation; `gvisor` with `0:3000`, `3000:0`, `4294967295:1` and `1:4294967295`. Each expects `ErrInvalid` and the reason of the design. Rows `0:0` on each kind, and `3000:3000` and `4294967294:4294967294` on `firecracker` and `gvisor`, expect no error. Removal test: remove the isolation allowlist, and the row `kubernetes` passes; remove the maximum, and the row `4294967295:1` passes. Denial-entry tests: `TestCoordinatorReleasesARefusedStepUser` (1.5) and `TestReleaseClaimAuditsARefusal` (1.6) read the release and the entry with outcome denied. Check: the test fails on main.
- [ ] 1.2 SECURITY. Add `TestCommandWritesTheStepUser` to the existing file pkg/launcher/launcher_test.go. Rows: `3000:3000`, `4294967294:1` and nil round trip through `launcher.Command` and `launcher.Parse`. The row `4294967295:1` is a refusal: `launcher.Parse` of the command line returns `ErrUsage`. Removal test: remove the write of `--step-gid`, and the row `3000:3000` fails with `ErrUsage`. Check: the test fails on main.
- [ ] 1.3 SECURITY. Add `TestCheckSandboxSpecRefuses` to the existing file pkg/launcher/launcher_test.go. Rows: spec `3000:3000` with flags `0:3000`; flags with a zero spec; a spec with no flags; `kubernetes` with matching values; `Args` that `launcher.Parse` refuses. Each expects `runner.ErrInvalid`, given straight to the check. Removal test: remove the compare, and the first row passes. Denial-entry tests: `TestCoordinatorReleasesARefusedStepUser` (1.5) and `TestReleaseClaimAuditsARefusal` (1.6). Check: the test fails on main.
- [ ] 1.4 SECURITY. Add `TestCoordinatorRefusesAStepUserMismatch` to the existing file internal/runnerproxysvc/coordinator_test.go, with the existing `fakeSandbox` and a fake `Opener`. A claim with a mismatch, and a claim with `kubernetes` and `3000:3000`, expect `ErrClaimFailed` and `ErrStepUserRefused`. They expect no call of `Opener.Open`, no proxy start and no call of `fakeSandbox.Start`. They expect one blocked line with reason `start-failed`. A row with matching values on `gvisor` expects one call of each. Removal test: remove the calls of the checks, and `Open` of the fake runs. Denial record: the blocked line, and 1.5. Check: the test fails on main.
- [ ] 1.5 SECURITY. Add `TestCoordinatorReleasesARefusedStepUser` to internal/runnerproxysvc/coordinator_test.go. Rows:
  - A mismatch expects one call of the fake `Opener.Release` with `step-user-refused` and no exit code.
  - A fake handle that ends with `ExitSandbox` expects one call with `launcher-exit` and the exit code 67. The exit codes 0, 1 and 2 expect no call.
  - A fake `Opener.Release` that fails expects the error joined to the returned error, and one log line `the release of the claim <operation> failed, and the claim ends when its lease expires: <reason>.`
  Removal test: remove the release call, and the count is 0. Check: the test fails on main.
- [ ] 1.6 SECURITY. Add `TestReleaseClaimAuditsARefusal` to the existing file internal/api/runnerapi/protocol_review_test.go. Rows:
  - `step-user-refused` expects a release, then one entry with action `claim-refused`, outcome denied, the changes `reason` and `release` `released`.
  - `launcher-exit` with 64, 65, 66 and 67 expects the same, with the change `exitCode`.
  - `launcher-exit` with 0, 1 and 68, `launcher-exit` with no exit code, and `step-user-refused` with an exit code expect 400 `invalid`, no release and no entry.
  - `image pull failed` and `step-user-refused\r\nx` expect a release and no entry.
  - A release that fails expects an entry with `release` `failed` and an error answer.
  - An audit store that fails expects the release, an error answer and one log line.
  - A sweep claim with `step-user-refused` expects 400 `invalid`.
  The test reads each entry through the audit store and checks that it comes after the release. Removal test: remove the audit call, and the first row finds no entry. Check: the test fails on main.
- [ ] 1.7 SECURITY. Add `TestReleaseClaimFailsThePhaseAfterThreeRefusals` to internal/api/runnerapi/protocol_review_test.go, and a conformance row for `Phase.Refusals` to pkg/job/jobtest. Three releases with `step-user-refused` of one phase expect the phase failed with the reason `the runner refused this phase 3 times.`, `release` `phase-failed` in the third entry, and no next claim. Two releases expect the phase in the queue with `Refusals` 2. Removal test: remove the bound, and the third release gives `released`. Check: the test fails on main.
- [ ] 1.8 SECURITY. The unit test of the e2e limit (task 4.1). Add the row "step user as non-root" to the table of cmd/dustpan-launcher/binary_test.go: the real binary runs with `--step-uid 3000 --step-gid 3000` as a non-root user. It expects `ExitSandbox` and `capability CAP_SETGID is missing from the effective set.` Then give the exit code to a `runnerproxysvc` coordinator with a fake handle, and expect the release with `launcher-exit` and 67. Check: the test fails on main.

## 2. Build

BLOCKED by launcher-step-user (task 3.8).

- [ ] 2.1 Add `StepUID` and `StepGID` to `runner.SandboxSpec`, `MaxStepID` and `runner.CheckStepUser` in the existing file pkg/runner/coordinator.go. Fill the two fields in the literals of internal/runnerproxysvc/coordinator_test.go. Check: 1.1 passes.
- [ ] 2.2 In the existing file pkg/launcher/launcher.go, make `Command` write `--step-uid` and `--step-gid`, and add `CheckSandboxSpec`. Give the check a defense-in-depth comment that names the launcher `Parse` and `newStepIdentity` as the other layers. Add no exit code. Check: 1.2 and 1.3 pass.
- [ ] 2.3 In the existing file internal/runnerproxysvc/coordinator.go, call `runner.CheckStepUser` and `launcher.CheckSandboxSpec` at the top of `Start`. Call them after the check of `Log` and before `Opener.Open`, each with a defense-in-depth comment. Add `ErrStepUserRefused` and `Opener.Release`. Release the claim after a refusal, and in `Phase.Wait` after an exit code of `DispositionRelease`. On a release error, stop the renewal and log the line of the design. Add the method to each fake `Opener`. Check: 1.4, 1.5 and 1.8 pass.

## 3. Release, record and bound

BLOCKED by launcher-step-user (task 3.8).

- [ ] 3.1 Add `runner.EventClaimRefused` with its audit rule in pkg/runner/audit.go. Add `ReleaseReasonStepUserRefused`, `ReleaseReasonLauncherExit` and `ReleaseRequest.ExitCode` in pkg/runner/protocol/protocol.go. Add `runner.EventClaimRefused` to the list of events in `TestEveryEventHasAnAuditRule` of pkg/runner/coordinator_test.go. Set `ExitCode` in the keyed `protocol.ReleaseRequest` literal of pkg/dustpan/sweep_claim_flow_test.go. Regenerate the API description and the clients with `make generate`. Check: `sqlc diff` is clean.
- [ ] 3.2 In internal/api/runnerapi/protocol.go, make `releaseClaim` check the reason and the exit code with the allowlist, call `giveBack` first, then append the entry with the release result. Check: 1.6 passes.
- [ ] 3.3 Count `Phase.Refusals` in the transaction of the release in pkg/job/claimer.go (`DurableClaimer.Release`), and fail the phase at 3 in the same transaction. Store the count: add `refusals` to `phaseBody` in internal/store/jobstore/body.go, and copy it in `encodePhase` and `decodePhase`. Check: 1.7 passes on both store adapters, and `go test ./internal/runnerproxysvc/ ./internal/api/runnerapi/ ./pkg/runner/... ./pkg/launcher/ ./pkg/job/...` passes.

## 4. E2e, gVisor and docs

BLOCKED by launcher-step-user (task 3.8).

- [ ] 4.1 Add the e2e step `TestCoordinatorStepUser` in the NEW file e2e/coordinator_step_user_test.go. It joins a fake runner of the isolation `gvisor` (like `e2e/launcher.go` `JoinFakeRunner`), and starts the real launcher binary through `runnerproxysvc.Coordinator` with a sandbox of the harness. A claim with `3000:3000` asserts the launcher log line `steps run as the step user 3000:3000.` and `runAs` in the job API. A claim with a mismatch asserts no launcher start, the blocked line `start-failed` and one audit entry with reason `step-user-refused` through the audit API. CI job: none. The e2e jobs `e2e-shard`, `e2e`, `e2e-journal`, `upgrade-test` and `e2e-binary` have no gVisor and no host with `CAP_SETUID` and `CAP_SETGID`. So the first claim skips with the reason, as a known limit. Task 1.8 covers the same check. The mismatch claim needs no capability and runs in `e2e-shard`. Check: `make e2e` with `-run TestCoordinatorStepUser` passes, and the PR body states the skip.
- [ ] 4.2 SECURITY. Verify the lines `CapBnd`, `CapPrm`, `CapEff`, `CapAmb` and `NoNewPrivs` of `/proc/self/status` under gVisor (`runsc`). Record the version of `runsc` and the lines in the PR body. `CapBnd` is recorded only, not checked. If a line is absent, the reader of `launcher-step-user` fails closed with `ExitSandbox`. Confirm that it has a row for each absent line, and report to the PM if it has not. Check: the PR body holds the lines, or the absent line and the exit code.
- [ ] 4.3 Add the section "The step user of a machine runner" to the NEW guide docs/guides/runner-step-user.md of the change launcher-step-user. It says that only `firecracker` and `gvisor` take a step user, from 1 to 4294967294. It gives the refusals of the coordinator with their one command, and a link to the capability rule of the launcher. It gives the bound of 3 refusals and the `curl` command that reads `runAs`. In docs/reference/runner-api.md, give the reasons `step-user-refused` and `launcher-exit`, the field `exitCode`, the answer 400 `invalid` and the audit entry `claim-refused` of `POST /claims/{operation}/release`. Check: `make docs-lint` reports nothing, and each command on the page runs in a test.
- [ ] 4.4 Usability check: a runner operator follows the section alone. Check: the PR body records where the path costs time.
- [ ] 4.5 `make check` with zero findings. Check: the output in the PR body.

## 5. Follow-up

- [ ] 5.1 A person with access to `OpenDustpan/dustpan-runner` files the follow-up there (Q1, lead, 2026-12-06). It holds:
  - The flag `--step-user <uid>:<gid>`, `runner.CheckStepUser` at the start, a log line with the effective value (also "none"), and the fill of `SandboxSpec`.
  - A sandbox adapter that gives exactly the capability rule of `launcher-step-user`.
  - The release with `step-user-refused`, or `launcher-exit` and the exit code of the launcher.
  - The process and the Kubernetes coordinators: the no-step-user drop of the mode `run` (task 0.3).
  - Test rows for a failed release (Q4): (a) after a failed release, the coordinator sends no renewal of the claim; (b) the claim ends at the expiry of its lease, and the next poll takes it over; (c) the record is `durable.Operation.Expiries` plus one coordinator log line with the reason.
  Check: the PR body links the follow-up, or names the person who files it.

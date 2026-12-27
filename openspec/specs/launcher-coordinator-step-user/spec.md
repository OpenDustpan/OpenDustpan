# launcher-coordinator-step-user Specification

## Purpose
This capability covers the step user of a machine runner in the shared coordinator code: the check of the step user, the two flags on the command line of the launcher, the refusal of a claim before its sandbox starts, the release of that claim with its audit entry, and the bound of 3 refusals of a phase. A runner operator reads each refusal in the audit log. Only a refusal before the sandbox starts is also in the job log: an exit of the launcher with 64 to 67 is in the audit log only. It stops at the runner binary: the setting of the step user and the sandbox adapters are not in this repository. No test runs the launcher in a gVisor sandbox yet.

## Requirements

### Requirement: Check of the step user setting

`runner.CheckStepUser` SHALL check the step user of a coordinator setting and of a claim. The check SHALL accept no step user. It SHALL accept a UID and a GID from 1 to 4294967294 only for the isolation `firecracker` or `gvisor`. Any other value SHALL return `ErrInvalid` with the reason. This repository has no coordinator setting: a coordinator that has one calls the check at its start, before it joins.

#### Scenario: step user on a Kubernetes runner
- **WHEN** `runner.CheckStepUser` gets the isolation `kubernetes` and `3000:3000`
- **THEN** it returns `ErrInvalid` with the reason `a step user is for the isolation firecracker or gvisor only, not kubernetes`

#### Scenario: group 0
- **WHEN** `runner.CheckStepUser` gets the isolation `gvisor` and `3000:0`
- **THEN** it returns `ErrInvalid` with the reason `the step user must have a user and a group, and neither can be 0`

#### Scenario: user above the maximum
- **WHEN** `runner.CheckStepUser` gets the isolation `gvisor` and `4294967295:1`
- **THEN** it returns `ErrInvalid` with the reason `the step user must have a user and a group of at most 4294967294`

#### Scenario: no step user
- **WHEN** `runner.CheckStepUser` gets the isolation `process` and `0:0`
- **THEN** it returns no error

### Requirement: Step user on the command line of the launcher

`launcher.Command` SHALL write `--step-uid <uid> --step-gid <gid>` in decimal when `Args.StepUser` is not nil. It SHALL write neither flag for a nil `Args.StepUser`. `launcher.Parse` of the result SHALL give the same `Args.StepUser`.

#### Scenario: round trip
- **WHEN** `launcher.Command` gets `Args.StepUser` `4294967294:1`
- **THEN** the command line holds `--step-uid 4294967294 --step-gid 1`, and `launcher.Parse` of it gives `4294967294:1`

#### Scenario: no step user
- **WHEN** `launcher.Command` gets a nil `Args.StepUser`
- **THEN** the command line holds no `--step-uid` and no `--step-gid`

### Requirement: Checks of the sandbox spec at the start of a claim

`runnerproxysvc.Coordinator.Start` SHALL call `runner.CheckStepUser` and `launcher.CheckSandboxSpec` after the check of `Log`, and before `Opener.Open`, the start of the job proxy and `Sandbox.Start`. `launcher.CheckSandboxSpec` SHALL parse `spec.Args` and compare the step user with `StepUID` and `StepGID` (lead, 2026-12-06).

#### Scenario: command line and spec differ
- **WHEN** a claim has `StepUID` 3000, `StepGID` 3000 and the flags `--step-uid 0 --step-gid 3000`
- **THEN** `Opener.Open` is not called, no sandbox starts, the job log gets the blocked line with reason `start-failed`, and `Start` returns `ErrClaimFailed`

#### Scenario: same step user
- **WHEN** a claim on `gvisor` has `StepUID` 3000, `StepGID` 3000 and the flags `--step-uid 3000 --step-gid 3000`
- **THEN** the sandbox starts

### Requirement: Result of a refusal at the start of a claim

On a refusal of a check at the start of a claim, no proxy session SHALL open, and no proxy and no sandbox SHALL start. The job log SHALL get the blocked line with the reason `start-failed`. `Start` SHALL return an error that wraps `ErrClaimFailed` and `ErrStepUserRefused` (lead, 2026-12-06).

#### Scenario: isolation refused at the start
- **WHEN** a claim on `kubernetes` has `StepUID` 3000 and `StepGID` 3000
- **THEN** `Opener.Open` is not called, the job log gets the blocked line with reason `start-failed`, and the error wraps `ErrStepUserRefused`

### Requirement: Capability rule of the launcher by reference

The launcher SHALL apply the capability rule of `launcher-step-user`, with `runner.CheckLauncherCapabilities` and the reader of `/proc/self/status`. The coordinator SHALL NOT define a second rule. A launcher that the rule refuses SHALL end with `ExitSandbox`, and the coordinator SHALL release the claim with the reason `launcher-exit` and the exit code 67 (lead, 2026-12-06).

#### Scenario: sandbox without a capability
- **WHEN** a coordinator starts the launcher with `3000:3000` and the sandbox gives no `CAP_SETGID`
- **THEN** the launcher ends with `ExitSandbox` and logs `capability CAP_SETGID is missing from the effective set.`, and the coordinator releases the claim with `launcher-exit` and the exit code 67

### Requirement: Allowlist of release reasons

The server SHALL check the reason and the exit code of a release with an allowlist. `step-user-refused` SHALL have no exit code. `launcher-exit` SHALL have an exit code of `launcher.DispositionRelease`: 64, 65, 66 or 67. Another exit code SHALL give 400 `invalid` and no release. Another reason text SHALL release the claim, add no refusal and write one audit entry `claim-released` with the reason. A reason that is over 256 bytes or has a character that is not printable SHALL give 400 `invalid` and no release. The reason `operation-pod-refused` is in the capability `operation-job`.

#### Scenario: exit code not allowed
- **WHEN** a runner releases a claim with `launcher-exit` and the exit code 1
- **THEN** the server answers 400 with the error code `invalid`, and the claim is not released

#### Scenario: other reason text
- **WHEN** a runner releases a claim with the reason `image pull failed`
- **THEN** the claim is released, the phase has no more refusals than before, and the audit log gets one entry `claim-released` with the outcome success and that reason

### Requirement: Record of a refused claim

The coordinator SHALL release a refused claim with `step-user-refused`, or with `launcher-exit` and the exit code. For these two reasons, the server SHALL release the claim first. Then it SHALL write one audit entry: action `runner:claim`, event `claim-refused`, the runner as subject, outcome denied, the reason, the exit code and the release result. If the append fails, the server SHALL answer with an error and log the reason, and the release SHALL stay (rev2, lead, 2026-12-06).

#### Scenario: refusal recorded
- **WHEN** a claim has a step user mismatch
- **THEN** the coordinator releases the claim with `step-user-refused`, the server releases it, and the audit log gets one entry with outcome denied, reason `step-user-refused` and release `released`

#### Scenario: launcher exit recorded
- **WHEN** the launcher of a claim ends with the exit code 67
- **THEN** the coordinator releases the claim with `launcher-exit` and the exit code 67, and the audit log gets one entry with outcome denied and exit code 67

### Requirement: A release that fails

If the release of a refused claim fails, the coordinator SHALL log one line with the operation and the reason and return an error that wraps `ErrReleaseFailed`, so that the runner can stop the renewal of the claim. The coordinator itself SHALL renew no claim. The claim SHALL end at the expiry of its lease, and the next poll SHALL take the operation over. The store SHALL add 1 to `durable.Operation.Expiries` (rev2, lead, 2026-12-06).

#### Scenario: release error
- **WHEN** the release of a refused claim returns an error
- **THEN** the coordinator logs the message `the release of the claim failed, and the claim ends when its lease expires` with the attributes `operation` and `reason`, the error that it returns wraps `ErrReleaseFailed`, and after the lease expiry a takeover adds 1 to `Expiries`

### Requirement: Bound on refusals

The release of a job phase with `step-user-refused`, `launcher-exit`, `operation-pod-refused`, `image-pull-failed`, `sandbox-start-failed` or `work-refused` SHALL add 1 to `job.Phase.Refusals` in the transaction of the release. When no cancel of the job is requested, the third refusal SHALL fail the phase in the same transaction with a reason that starts with `the runner refused this phase 3 times.` and names the reason of the last release, and the audit entry SHALL have release `phase-failed` (rev2, lead, 2026-12-06).

#### Scenario: third refusal
- **WHEN** a runner releases the same phase with `step-user-refused` 3 times
- **THEN** the phase fails with the reason `the runner refused this phase 3 times. The last reason is step-user-refused.`, and no claim of the phase follows

#### Scenario: third refusal during a cancel
- **WHEN** a runner releases the same phase with `step-user-refused` for the third time after a cancel of the job was requested
- **THEN** the job ends canceled, and its reason does not start with `the runner refused this phase 3 times.`

#### Scenario: second refusal
- **WHEN** a runner releases the same phase with `step-user-refused` 2 times
- **THEN** the phase is in the queue again with `Refusals` 2

#### Scenario: an image that no runner can get
- **WHEN** runners release the same phase with `image-pull-failed` 3 times
- **THEN** the phase fails with the reason `the runner refused this phase 3 times. The last reason is image-pull-failed.`

#### Scenario: a runner that stops
- **WHEN** runners release the same phase with `runner-stopping` 4 times
- **THEN** the phase waits for the next claim, and its count of refusals is 0

### Requirement: Actions as the step user by reference

The coordinator SHALL do no action as the step user. The rule that each action as the step user runs in a short-lived child of the launcher is in `launcher-step-user` and `launcher-helper-socket` (lead, 2026-12-06).

#### Scenario: no action as the step user in the coordinator
- **WHEN** a reviewer searches `internal/runnerproxysvc` for a command with a step credential, `Fchown` and `CAP_CHOWN`
- **THEN** the search finds none

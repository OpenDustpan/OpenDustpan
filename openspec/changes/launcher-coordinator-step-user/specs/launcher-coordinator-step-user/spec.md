## ADDED Requirements

### Requirement: Check of the step user setting

A coordinator SHALL check its step user with `runner.CheckStepUser` at its start, before it joins. The check SHALL accept no step user. It SHALL accept a UID and a GID that are both not 0 only for the isolation `firecracker` or `gvisor`. Any other value SHALL return `ErrInvalid` with the reason, and the coordinator SHALL NOT join.

#### Scenario: step user on a Kubernetes runner
- **WHEN** `runner.CheckStepUser` gets the isolation `kubernetes` and `3000:3000`
- **THEN** it returns `ErrInvalid` with the reason `a step user is for the isolation firecracker or gvisor only, not kubernetes.`

#### Scenario: group 0
- **WHEN** `runner.CheckStepUser` gets the isolation `gvisor` and `3000:0`
- **THEN** it returns `ErrInvalid` with the reason `the step user must have a user and a group, and neither can be 0.`

#### Scenario: no step user
- **WHEN** `runner.CheckStepUser` gets the isolation `process` and `0:0`
- **THEN** it returns no error

### Requirement: Step user on the command line of the launcher

`launcher.Command` SHALL write `--step-uid <uid> --step-gid <gid>` in decimal when `Args.StepUser` is not zero. It SHALL write neither flag for a zero `Args.StepUser`. `launcher.Parse` of the result SHALL give the same `Args.StepUser`.

#### Scenario: round trip
- **WHEN** `launcher.Command` gets `Args.StepUser` `3000:3000`
- **THEN** the command line holds `--step-uid 3000 --step-gid 3000`, and `launcher.Parse` of it gives `3000:3000`

#### Scenario: no step user
- **WHEN** `launcher.Command` gets a zero `Args.StepUser`
- **THEN** the command line holds no `--step-uid` and no `--step-gid`

### Requirement: Check of the sandbox spec before the start

Before `Sandbox.Start`, the coordinator SHALL call `launcher.CheckSandboxSpec`. It SHALL parse `spec.Args` and compare the step user with `StepUID` and `StepGID`. It SHALL apply `runner.CheckStepUser` again. On a refusal, no sandbox SHALL start, the job log SHALL get the blocked line with the reason `start-failed`, and the claim SHALL fail with `ErrClaimFailed` (lead, 2026-12-06).

#### Scenario: command line and spec differ
- **WHEN** a claim has `StepUID` 3000, `StepGID` 3000 and the flags `--step-uid 0 --step-gid 3000`
- **THEN** no sandbox starts, the job log gets the blocked line with reason `start-failed`, and `Start` returns `ErrClaimFailed`

#### Scenario: same step user
- **WHEN** a claim on `gvisor` has `StepUID` 3000, `StepGID` 3000 and the flags `--step-uid 3000 --step-gid 3000`
- **THEN** the sandbox starts, and the launcher logs `steps run as the step user 3000:3000.`

### Requirement: Record of a refused step user

After a refusal of `launcher.CheckSandboxSpec`, the coordinator SHALL release the claim with the reason `step-user-refused`. For that reason, the server SHALL write one audit entry before the release: action `claim-refused`, the runner as subject, outcome failure, reason `step-user-refused`. It SHALL write no entry with another reason text. If the append fails, the server SHALL NOT release the claim (lead, 2026-12-06).

#### Scenario: refusal recorded
- **WHEN** a claim has a step user mismatch
- **THEN** the coordinator releases the claim with `step-user-refused`, and the audit log gets one entry with outcome failure and reason `step-user-refused`

#### Scenario: other reason text
- **WHEN** a runner releases a claim with the reason `image pull failed`
- **THEN** the claim is released, and the audit log gets no entry

### Requirement: Capability set of the launcher

This requirement is the one definition of the capability set of the launcher (lead, 2026-12-06). With a step user, the bounding, permitted and effective sets SHALL hold exactly `CAP_SETUID` and `CAP_SETGID`, and the ambient set SHALL be empty. `PR_SET_NO_NEW_PRIVS` SHALL be set. With no step user, all four sets SHALL be empty. `runner.StepUserCapabilities()` SHALL return this set. Any other set SHALL end the launcher with `ExitSandbox`.

#### Scenario: capability missing
- **WHEN** the launcher has the step user `3000:3000` and no `CAP_SETUID` in its effective set
- **THEN** `runner.CheckLauncherCapabilities` returns `ErrInvalid` with the reason `capability CAP_SETUID is missing from the effective set.`, and the launcher ends with `ExitSandbox`

#### Scenario: extra capability
- **WHEN** the launcher has the step user `3000:3000` and `CAP_SYS_ADMIN` in its bounding set
- **THEN** `runner.CheckLauncherCapabilities` returns `ErrInvalid` with the reason `the bounding set has the capability 21, which is not in the step user capabilities.`

#### Scenario: no step user
- **WHEN** the launcher has no step user and `CAP_SETUID` in its permitted set
- **THEN** `runner.CheckLauncherCapabilities` returns `ErrInvalid`, and the launcher ends with `ExitSandbox`

### Requirement: Actions as the step user in a child process

The launcher SHALL do each action as the step user in a short-lived child process with the step credential: a directory creation, a write into a directory of the step user, the read of the checkout, and the signal to the process group at a timeout, a cancel or a lost claim. A file from the child SHALL have the step user as owner with no `fchown`. A failed group kill SHALL fail the step closed, with a record (lead, 2026-12-06).

#### Scenario: group kill refused
- **WHEN** the signal to the process group of a step at a timeout returns `EPERM`
- **THEN** the step fails, and the step end records the reason

#### Scenario: directory of the step user
- **WHEN** the launcher makes the work directory of a step for the step user `3000:3000`
- **THEN** a child with the credential `3000:3000` makes it, and its owner is `3000:3000` with no `fchown`

### Requirement: Exit codes of a refused step user

The launcher SHALL keep its exit codes for a step user from a coordinator. A step user that `launcher-step-user` refuses as a value SHALL end the launcher with `ExitUsage`. A capability set that the requirement "Capability set of the launcher" refuses SHALL end it with `ExitSandbox`. This change SHALL add no exit code.

#### Scenario: sandbox without a capability
- **WHEN** a coordinator starts the launcher with `3000:3000` and no `CAP_SETGID`
- **THEN** the launcher ends with `ExitSandbox`, and the coordinator reads that exit code

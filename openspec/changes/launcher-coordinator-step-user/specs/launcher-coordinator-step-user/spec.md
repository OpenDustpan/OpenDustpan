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

Before `Sandbox.Start`, the coordinator SHALL call `launcher.CheckSandboxSpec`. It SHALL parse `spec.Args` and compare the step user with `StepUID` and `StepGID`. It SHALL apply `runner.CheckStepUser` again. On a refusal, no sandbox SHALL start, the job log SHALL get the blocked line with the reason `start-failed`, and the claim SHALL fail with `ErrClaimFailed`.

#### Scenario: command line and spec differ
- **WHEN** a claim has `StepUID` 3000, `StepGID` 3000 and the flags `--step-uid 0 --step-gid 3000`
- **THEN** no sandbox starts, the job log gets the blocked line with reason `start-failed`, and `Start` returns `ErrClaimFailed`

#### Scenario: same step user
- **WHEN** a claim on `gvisor` has `StepUID` 3000, `StepGID` 3000 and the flags `--step-uid 3000 --step-gid 3000`
- **THEN** the sandbox starts, and the launcher logs `steps run as the step user 3000:3000.`

### Requirement: Exit codes of a refused step user

The launcher SHALL keep its exit codes for a step user from a coordinator. A step user that `launcher-step-user` refuses as a value SHALL end the launcher with `ExitUsage`. A sandbox that gives the launcher no `CAP_SETUID` or no `CAP_SETGID` SHALL end it with `ExitSandbox`. This change SHALL add no exit code.

#### Scenario: sandbox without the capabilities
- **WHEN** a coordinator starts the launcher with `3000:3000` and no `CAP_SETGID`
- **THEN** the launcher ends with `ExitSandbox`, and the coordinator reads that exit code

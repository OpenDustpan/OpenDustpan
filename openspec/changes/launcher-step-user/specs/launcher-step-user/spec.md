## ADDED Requirements

### Requirement: Source of the step user

The launcher SHALL take the step user only from the flags `--step-uid` and `--step-gid` of `run`. Both flags or none SHALL be given. A value SHALL be decimal digits with a value of at most 2^32-1. Any other value SHALL end the launcher with `ExitUsage` before the handoff.

#### Scenario: one flag without the other
- **WHEN** `run` gets `--step-uid 3000` and no `--step-gid`
- **THEN** the launcher ends with `ExitUsage` before the handoff

#### Scenario: value out of range
- **WHEN** `run` gets `--step-uid 4294967296 --step-gid 3000`
- **THEN** the launcher ends with `ExitUsage` before the handoff

### Requirement: Check of the step user at the start

The launcher SHALL check the step user once, before the handoff. It SHALL refuse UID 0, GID 0, the UID of the launcher and the GID of the launcher with `ExitUsage`. It SHALL refuse a step user when its effective capability set has no `CAP_SETUID` or no `CAP_SETGID`, with `ExitSandbox`. It SHALL refuse a work directory that the step user cannot search, with `ExitSandbox`. No refusal SHALL fall back to the launcher user.

#### Scenario: step user is user 0
- **WHEN** the step user is `0:2000`
- **THEN** the launcher logs `the step user must not be user 0 or group 0.` and ends with `ExitUsage` before the handoff

#### Scenario: step user is the launcher user
- **WHEN** the launcher runs as UID 2000 and the step user is `2000:3000`
- **THEN** the launcher logs `the step user must not be the user of the launcher (2000).` and ends with `ExitUsage`

#### Scenario: step group is the launcher group
- **WHEN** the launcher runs as `2000:2000` and the step user is `3000:2000`
- **THEN** the launcher logs `the step group must not be the group of the launcher (2000).` and ends with `ExitUsage` before the handoff

#### Scenario: capability missing
- **WHEN** the step user is `3000:3000` and the effective set of the launcher has no `CAP_SETGID`
- **THEN** the launcher logs `the launcher cannot run steps as user 3000: capability CAP_SETGID is missing.` and ends with `ExitSandbox`

#### Scenario: work directory not searchable
- **WHEN** the step user is `3000:3000` and the work directory has mode 0700 with the launcher as owner
- **THEN** the launcher logs `the step user 3000 cannot reach the work directory /dustpan/work.` and ends with `ExitSandbox`

#### Scenario: no step user
- **WHEN** no step user is configured and the launcher runs as `65532:65532`
- **THEN** the launcher logs `steps run as the launcher user 65532:65532.` and starts each step with no `Credential`

### Requirement: Credential of the step command

With a separate step user, the launcher SHALL start each step with `SysProcAttr.Credential` set to the UID and GID of the step user. The start SHALL clear the supplementary groups of the step. Before the start, it SHALL compare the `Credential` with the checked step user again. After the start, it SHALL read `/proc/<pid>/status` and compare the `Uid:` and `Gid:` lines. A mismatch or a failed read SHALL kill the process group and fail the step.

#### Scenario: step runs as the step user
- **WHEN** the step user is `3000:3000` and a step runs `id -u` and `id -G`
- **THEN** the log of the step holds `3000` and `3000`, and no other group

#### Scenario: credential changed before the start
- **WHEN** the command of a step has a `Credential` with UID 0 at the check before the start
- **THEN** the step does not start, and the step end gives exit code -1 with the reason `the step command does not run as the step user 3000:3000.`

#### Scenario: started process has another user
- **WHEN** `/proc/<pid>/status` of the started step shows `Uid: 0 0 0 0`
- **THEN** the launcher kills the process group of the step and the step fails with the reason `the step process runs as user 0, not the step user 3000.`

#### Scenario: step has no capability
- **WHEN** a step of the step user `3000:3000` reads `CapEff` in `/proc/self/status`
- **THEN** the value is `0000000000000000`

### Requirement: Owner of the directories of a step

With a separate step user, the launcher SHALL create the checkout, the home, the temporary directory and the directory of each step with mode 0700. Their owner SHALL be the step user and its group. It SHALL set the owner and the mode on an open descriptor, check both with `fstat`, and follow no link. A wrong owner or mode SHALL fail the step before its start. The secrets directory of the memory volume SHALL stay with the launcher user.

#### Scenario: owner of the checkout
- **WHEN** the step user is `3000:3000` and the launcher prepares the work directory
- **THEN** `checkout`, `home` and `tmp` have owner `3000:3000` and mode 0700

#### Scenario: owner not changed
- **WHEN** the change of owner of a new directory has no effect
- **THEN** the step does not start, and the step end gives the reason `the step directory has owner 65532, not the step user 3000.`

#### Scenario: link at the name
- **WHEN** a link exists at the name of the next directory
- **THEN** the launcher does not follow it, and the step fails before its start

### Requirement: Record of the user of a step

The step end SHALL carry `runAs` with the `uid` and the `gid` of the step, also for the launcher user. The server SHALL refuse a step end with no `runAs` or with a value outside 0 to 2^32-1. It SHALL also refuse a `runAs` other than the step user of the session. The answer SHALL be status 400 with error code `invalid`. The audit entry SHALL be `runner.step.end-refused` with outcome denied. The job API SHALL show `runAs` on each step.

#### Scenario: job API shows the user
- **WHEN** a step ran as `3000:3000` and an operator reads the job
- **THEN** the step in `GET /api/dustpan/v1/namespaces/acme/jobs/<job_id>` holds `"runAs": {"uid": 3000, "gid": 3000}`

#### Scenario: step end without runAs
- **WHEN** a launcher sends a step end with no `runAs`
- **THEN** the server answers 400 with error code `invalid`, stores no step end, and writes `runner.step.end-refused` with outcome denied

### Requirement: Audit of the step user of a phase

The session request SHALL carry `stepUser` with the `uid` and the `gid` of a separate step user, or no `stepUser` for the launcher user. The server SHALL refuse a `stepUser` with UID 0, GID 0 or a value above 2^32-1, with status 400 and error code `invalid`. For each session request with a valid `stepUser`, the server SHALL write one audit entry `runner.phase.step-user` with outcome allowed, the UID and the GID.

#### Scenario: phase with a step user
- **WHEN** a launcher with the step user `3000:3000` exchanges its handoff token and runs three steps
- **THEN** the server writes one audit entry `runner.phase.step-user` with outcome allowed, UID 3000 and GID 3000

#### Scenario: phase as the launcher user
- **WHEN** a launcher with no step user exchanges its handoff token
- **THEN** the server writes no audit entry `runner.phase.step-user`

#### Scenario: run as another user than the session
- **WHEN** the session has the step user `3000:3000` and a step end carries `"runAs": {"uid": 3001, "gid": 3000}`
- **THEN** the server answers 400 with error code `invalid`, stores no step end, and writes `runner.step.end-refused` with outcome denied

### Requirement: Audit of a refused step user

The server SHALL write the audit entry `runner.session.refused` with outcome denied for each session request whose `stepUser` it refuses. The reason SHALL be `step-user-invalid` for a `uid` or `gid` of 0. The reason SHALL be `step-user-range` for a `uid` or `gid` that is not a whole number from 0 to 2^32-1.

#### Scenario: session request with step user 0
- **WHEN** a session request carries `"stepUser": {"uid": 0, "gid": 3000}`
- **THEN** the server answers 400 with error code `invalid`, opens no session, and writes `runner.session.refused` with outcome denied and reason `step-user-invalid`

#### Scenario: session request with a step user out of range
- **WHEN** a session request carries `"stepUser": {"uid": 4294967296, "gid": 3000}`
- **THEN** the server answers 400 with error code `invalid`, opens no session, and writes `runner.session.refused` with outcome denied and reason `step-user-range`

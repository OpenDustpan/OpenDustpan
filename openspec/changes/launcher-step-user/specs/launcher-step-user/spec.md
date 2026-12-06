## ADDED Requirements

### Requirement: Check of the step user at the start

The launcher SHALL check the step user once, before the handoff. It SHALL refuse UID 0, GID 0 and the UID of the launcher with exit code 64. It SHALL refuse a step user when its effective capability set has no `CAP_SETUID` or no `CAP_SETGID`, with exit code 67. It SHALL refuse a work directory that the step user cannot search, with exit code 67. No refusal SHALL fall back to the launcher user.

#### Scenario: step user is user 0
- **WHEN** the step user is `0:2000`
- **THEN** the launcher logs `the step user must not be user 0 or group 0.` and ends with exit code 64 before the handoff

#### Scenario: step user is the launcher user
- **WHEN** the launcher runs as UID 2000 and the step user is `2000:3000`
- **THEN** the launcher logs `the step user must not be the user of the launcher (2000).` and ends with exit code 64

#### Scenario: capability missing
- **WHEN** the step user is `3000:3000` and the effective set of the launcher has no `CAP_SETGID`
- **THEN** the launcher logs `the launcher cannot run steps as user 3000: capability CAP_SETGID is missing.` and ends with exit code 67

#### Scenario: work directory not searchable
- **WHEN** the step user is `3000:3000` and the work directory has mode 0700 with the launcher as owner
- **THEN** the launcher logs `the step user 3000 cannot reach the work directory /dustpan/work.` and ends with exit code 67

#### Scenario: no step user
- **WHEN** no step user is configured and the launcher runs as `65532:65532`
- **THEN** the launcher logs `steps run as the launcher user 65532:65532.` and starts each step with no `Credential`

### Requirement: Credential of the step command

With a separate step user, the launcher SHALL start each step with `SysProcAttr.Credential` set to the UID and GID of the step user. The step SHALL have no supplementary groups. Before the start, it SHALL compare the `Credential` with the checked step user again. After the start, it SHALL read `/proc/<pid>/status` and compare the `Uid:` and `Gid:` lines. A mismatch or a failed read SHALL kill the process group and fail the step.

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

The step end SHALL carry `runAs` with the `uid` and the `gid` of the step, also for the launcher user. The server SHALL refuse a step end with no `runAs` or with a value outside 0 to 2^32-1. The answer SHALL be status 400 with error code `invalid`. The audit entry SHALL be `runner.step.end-refused` with outcome denied. The job API SHALL show `runAs` on each step.

#### Scenario: job API shows the user
- **WHEN** a step ran as `3000:3000` and an operator reads the job
- **THEN** the step in `GET /api/dustpan/v1/namespaces/acme/jobs/<job_id>` holds `"runAs": {"uid": 3000, "gid": 3000}`

#### Scenario: step end without runAs
- **WHEN** a launcher sends a step end with no `runAs`
- **THEN** the server answers 400 with error code `invalid`, stores no step end, and writes `runner.step.end-refused` with outcome denied

## ADDED Requirements

### Requirement: Source of the step user

The launcher SHALL take the step user only from the flags `--step-uid` and `--step-gid` of `run`. Both flags or none SHALL be given. A value SHALL be decimal digits with no leading zero, at most 4294967294. Any other value SHALL end the launcher with `ExitUsage` before the session exchange.

#### Scenario: one flag without the other
- **WHEN** `run` gets `--step-uid 3000` and no `--step-gid`
- **THEN** the launcher ends with `ExitUsage` before the session exchange

#### Scenario: value out of range
- **WHEN** `run` gets `--step-uid 4294967295 --step-gid 3000`
- **THEN** the launcher ends with `ExitUsage` before the session exchange

#### Scenario: leading zero
- **WHEN** `run` gets `--step-uid 03000 --step-gid 3000`
- **THEN** the launcher ends with `ExitUsage` before the session exchange

### Requirement: Check of the step user at the start

The launcher SHALL check the step user once, before the session exchange. It SHALL refuse UID 0, GID 0, the UID of the launcher and the GID of the launcher with `ExitUsage`. It SHALL refuse a step user when `runner.CheckLauncherCapabilities` refuses its capability sets, with `ExitSandbox`. It SHALL refuse a work directory that the step user cannot search and write, with `ExitSandbox`. No refusal SHALL fall back to the launcher user.

#### Scenario: step user is user 0
- **WHEN** the step user is `0:2000`
- **THEN** the launcher logs `the step user must not be user 0 or group 0.` and ends with `ExitUsage` before the session exchange

#### Scenario: step user is the launcher user
- **WHEN** the launcher runs as UID 2000 and the step user is `2000:3000`
- **THEN** the launcher logs `the step user must not be the user of the launcher (2000).` and ends with `ExitUsage`

#### Scenario: step group is the launcher group
- **WHEN** the launcher runs as `2000:2000` and the step user is `3000:2000`
- **THEN** the launcher logs `the step group must not be the group of the launcher (2000).` and ends with `ExitUsage` before the session exchange

#### Scenario: capability sets refused
- **WHEN** the step user is `3000:3000` and `runner.CheckLauncherCapabilities` refuses the capability sets of the launcher
- **THEN** the launcher logs `the launcher cannot run steps as user 3000: <reason>` with the reason of the check, and ends with `ExitSandbox`

#### Scenario: work directory not reachable
- **WHEN** the step user is `3000:3000` and the work directory has mode 0700 with the launcher as owner
- **THEN** the launcher logs `the step user 3000 cannot reach the work directory /dustpan/work.` and ends with `ExitSandbox`

#### Scenario: no step user
- **WHEN** no step user is configured and the launcher runs as `65532:65532`
- **THEN** the launcher logs `steps run as the launcher user 65532:65532.` and starts each step with no `Credential`

### Requirement: Child process of the step user

The launcher SHALL do each action as the step user in a short-lived child process. The child SHALL start from `/proc/self/exe` as `dustpan-step-child`, with the step credential, an empty environment, a new session and no extra files. It SHALL set `no_new_privs` and `PR_SET_DUMPABLE` 0. It SHALL refuse a non-empty environment and each operation outside its allowlist. It SHALL end itself after 5 seconds.

#### Scenario: operation outside the allowlist
- **WHEN** the child gets the operation `chmod checkout 0777`
- **THEN** the child changes nothing, writes one line to standard error and ends with exit code 1

#### Scenario: environment not empty
- **WHEN** the child starts with the variable `HOME` set
- **THEN** the child does no operation and ends with exit code 1

### Requirement: Credential of the step command

With a separate step user, the launcher SHALL start each step with a `Credential` of the step user and no supplementary groups. Before the start, it SHALL compare the `Credential` with the checked step user again. After the start, all four `Uid:` fields and all four `Gid:` fields of `/proc/<pid>/status` SHALL name the step user. The `Groups:` line SHALL be empty. A mismatch or a failed read SHALL kill the group and fail the step.

#### Scenario: step runs as the step user
- **WHEN** the step user is `3000:3000` and a step runs `id -u` and `id -G`
- **THEN** the log of the step holds `3000` and `3000`, and no other group

#### Scenario: credential changed before the start
- **WHEN** the command of a step has a `Credential` with UID 0 at the check before the start
- **THEN** the step does not start, and the step end gives exit code -1 with the reason `the step command does not run as the step user 3000:3000.`

#### Scenario: started process has another saved user
- **WHEN** `/proc/<pid>/status` of the started step shows `Uid: 3000 3000 0 3000`
- **THEN** the launcher kills the process group of the step and the step fails with the reason `the step process runs as user 0, not the step user 3000.`

#### Scenario: status read refused
- **WHEN** the read of `/proc/<pid>/status` fails with `EACCES` because `/proc` has `hidepid`
- **THEN** the launcher kills the process group of the step and the step fails

#### Scenario: step has no capability
- **WHEN** a step of the step user `3000:3000` reads `CapEff` in `/proc/self/status`
- **THEN** the value is `0000000000000000`

### Requirement: Owner of the directories of the step user

Before the session exchange, a child of a separate step user SHALL create the checkout, the home and the temporary directory with `mkdirat` and mode 0700. The child SHALL refuse a name that exists. The launcher SHALL check the owner and the mode with `Lstat`. Each refusal SHALL end the launcher with `ExitSandbox` and no step end. The secrets directory SHALL stay with the launcher user.

#### Scenario: owner of the checkout
- **WHEN** the step user is `3000:3000` and the launcher prepares the work directory
- **THEN** `checkout`, `home` and `tmp` have owner `3000:3000` and mode 0700

#### Scenario: directory exists
- **WHEN** a directory or a link exists at the name `checkout`
- **THEN** the launcher logs `the directory checkout of the step user cannot be created: <reason>.`, changes no mode, and ends with `ExitSandbox` before the session exchange

#### Scenario: owner differs
- **WHEN** the new directory `home` has the owner `65532:65532`
- **THEN** the launcher ends with `ExitSandbox` before the session exchange and sends no step end

### Requirement: Step root and directory of each step

The launcher SHALL create one step root next to its secrets directory on the memory volume, named `steps-` and at most 10 digits. Its owner SHALL be the launcher user, with mode 0711. The launcher SHALL check type, owner and mode with `Lstat`, and refuse a link, with `ExitSandbox`. Each step SHALL get the directory `s-<index>` in the step root, with mode 0700 and an index from 0 to 9999.

#### Scenario: step root with a wrong mode
- **WHEN** the step root has mode 0755 after its creation
- **THEN** the launcher ends with `ExitSandbox` before the session exchange

#### Scenario: directory of a step
- **WHEN** the step user is `3000:3000` and the step with index 2 starts
- **THEN** the directory `s-2` in the step root has owner `3000:3000` and mode 0700, and a child of the step user created it

#### Scenario: step index out of bound
- **WHEN** a phase has a step with index 10000
- **THEN** that step does not start, and its step end gives exit code -1 and the reason `the step index 10000 is above 9999.`

### Requirement: Removal of the directory of a step

At the end of each step, the launcher SHALL remove its directory. With a separate step user, a child with the step credential SHALL remove it. A failed removal SHALL start no later step. The step end of the next step, when one exists, SHALL give exit code -1 and the reason `the directory of the previous step could not be removed: <error>.` The launcher SHALL then end with `ExitSandbox`.

#### Scenario: removal fails
- **WHEN** the step user is `3000:3000` and the removal of `s-0` fails
- **THEN** the step with index 1 does not start, its step end gives the reason of the removal, and the launcher ends with `ExitSandbox`

### Requirement: Signals to the process group of a step

With a separate step user, the launcher SHALL send each signal to the process group of a step through a child with the step credential. The signals and the times of a timeout and a cancel SHALL not change. A failed signal SHALL fail the step and the phase, with the reason in the step end. At a lost claim, the launcher SHALL also end with `ExitSandbox`.

#### Scenario: timeout of a step of the step user
- **WHEN** a step of the step user `3000:3000` runs past its timeout
- **THEN** a child sends `SIGINT` and then `SIGKILL` to the process group, and the step end gives the timeout

#### Scenario: group kill refused
- **WHEN** the signal to the process group of a step fails with `EPERM`
- **THEN** the step and the phase fail, and the step end gives the reason `the launcher could not signal the process group of the step: operation not permitted.`

### Requirement: Places without a step user

The `process` coordinator and the Kubernetes coordinator SHALL start the launcher with no `--step-uid` and no `--step-gid`. Their steps SHALL run as the launcher user.

#### Scenario: process sandbox
- **WHEN** the `process` coordinator starts a launcher
- **THEN** the command line of the launcher has no `--step-uid` and no `--step-gid`

### Requirement: Record of the user of a step

The step end SHALL carry `runAs` with the `uid` and the `gid` of the step, each from 0 to 4294967294. The server SHALL refuse a step end with no `runAs`, a bad value, or a `runAs` other than the step user of the session. The answer SHALL be status 400 with error code `invalid`, and the audit entry `runner.step.end-refused`. A step with no stored `runAs` SHALL show `"runAs": null` in the job API.

#### Scenario: job API shows the user
- **WHEN** a step ran as `3000:3000` and an operator reads the job
- **THEN** the step in `GET /api/dustpan/v1/namespaces/acme/jobs/<job_id>` holds `"runAs": {"uid": 3000, "gid": 3000}`

#### Scenario: step with no record of its user
- **WHEN** a step has no step end and an operator reads the job
- **THEN** the step holds `"runAs": null`, not `{"uid": 0, "gid": 0}`

#### Scenario: step end without runAs
- **WHEN** a launcher sends a step end with no `runAs`
- **THEN** the server answers 400 with error code `invalid`, stores no step end, and writes `runner.step.end-refused` with outcome denied

#### Scenario: run as another user than the session
- **WHEN** the session has the step user `3000:3000` and a step end carries `"runAs": {"uid": 3001, "gid": 3000}`
- **THEN** the server answers 400 with error code `invalid`, stores no step end, and writes `runner.step.end-refused` with outcome denied

### Requirement: Audit of the step user of a phase

The session request SHALL carry `stepUser` with the `uid` and the `gid` of a separate step user, or no `stepUser` for the launcher user. The server SHALL store the step user with the session. For each session request with a valid `stepUser`, the server SHALL write one audit entry `runner.phase.step-user` with outcome allowed, the UID and the GID.

#### Scenario: phase with a step user
- **WHEN** a launcher with the step user `3000:3000` exchanges its handoff token and runs three steps
- **THEN** the server writes one audit entry `runner.phase.step-user` with outcome allowed, UID 3000 and GID 3000

#### Scenario: phase as the launcher user
- **WHEN** a launcher with no step user exchanges its handoff token
- **THEN** the server writes no audit entry `runner.phase.step-user`

### Requirement: Audit of a refused step user

After the proof and nonce checks, the server SHALL check `stepUser` with an allowlist. It SHALL be an object with exactly the keys `uid` and `gid`. Each value SHALL be a decimal integer from 1 to 4294967294, with no sign, fraction, exponent or leading zero. Each refusal SHALL give status 400, error code `invalid` and `runner.session.refused` with the fixed reason of its class. The entry SHALL hold no raw text.

#### Scenario: session request with step user 0
- **WHEN** a session request carries `"stepUser": {"uid": 0, "gid": 3000}`
- **THEN** the server answers 400 with error code `invalid`, opens no session, and writes `runner.session.refused` with outcome denied and reason `step-user-invalid`

#### Scenario: session request with a step user out of range
- **WHEN** a session request carries `"stepUser": {"uid": 4294967295, "gid": 3000}`
- **THEN** the server answers 400 with error code `invalid`, opens no session, and writes `runner.session.refused` with reason `step-user-range`

#### Scenario: unknown key
- **WHEN** a session request carries `"stepUser": {"uid": 3000, "gid": 3000, "groups": [0]}`
- **THEN** the server answers 400, opens no session, and writes `runner.session.refused` with reason `step-user-key-unknown` and no text of the request

#### Scenario: null step user
- **WHEN** a session request carries `"stepUser": null`
- **THEN** the server answers 400, opens no session, and writes `runner.session.refused` with reason `step-user-null`

### Requirement: Step user in the proxy exchange

The proxy session exchange SHALL refuse each session request with a `stepUser`, also a valid one. The answer SHALL be status 400 with error code `invalid`. The audit entry SHALL be `runner.session.refused` with outcome denied and reason `step-user-proxy`.

#### Scenario: proxy request with a step user
- **WHEN** a proxy session request carries `"stepUser": {"uid": 3000, "gid": 3000}`
- **THEN** the server answers 400, opens no session, and writes `runner.session.refused` with reason `step-user-proxy`

# launcher-step-user Specification

## Purpose
The launcher runs the steps of a phase as another user than its own, so that a step cannot read the job token, the secrets or the processes of the launcher.

## Requirements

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

The launcher SHALL check the step user once, before the session exchange. It SHALL refuse UID 0, GID 0, the UID and the GID of the launcher with `ExitUsage`. It SHALL refuse, with `ExitSandbox`, a work directory that the step user cannot search and write, and a memory volume directory that it cannot search. No refusal SHALL fall back to the launcher user.

#### Scenario: step user is user 0
- **WHEN** the step user is `0:2000`
- **THEN** the launcher logs an error that ends with `the step user must not be user 0` and ends with `ExitUsage` before the session exchange

#### Scenario: step user is the launcher user
- **WHEN** the launcher runs as UID 2000 and the step user is `2000:3000`
- **THEN** the launcher logs an error that ends with `the step user must not be the user of the launcher (2000)` and ends with `ExitUsage`

#### Scenario: step group is the launcher group
- **WHEN** the launcher runs as `2000:2000` and the step user is `3000:2000`
- **THEN** the launcher logs an error that ends with `the step group must not be the group of the launcher (2000)` and ends with `ExitUsage` before the session exchange

#### Scenario: work directory not reachable
- **WHEN** the step user is `3000:3000` and the work directory has mode 0700 with the launcher as owner
- **THEN** the launcher logs an error with the text `the step user cannot use the work directory` and the user and group 3000, and ends with `ExitSandbox`

#### Scenario: no step user
- **WHEN** no step user is configured and the launcher runs as `65532:65532`
- **THEN** the launcher logs the message `steps run as the launcher user` with `uid=65532` and `gid=65532`, and starts each step with no `Credential`

### Requirement: Capability sets of the launcher

In `run` mode with a step user, the launcher SHALL read its capability sets once, before the session exchange. Permitted and effective SHALL be exactly `CAP_SETUID` and `CAP_SETGID`, and ambient empty. `NoNewPrivs` SHALL be 1. The bounding set SHALL not be checked. The rule for a launcher with no step user is in the capability `launcher-no-step-user-capability-drop`. A refusal SHALL end with `ExitSandbox`. The launcher SHALL be built with `CGO_ENABLED=0`.

#### Scenario: capability missing
- **WHEN** the step user is `3000:3000` and the effective set has no `CAP_SETUID`
- **THEN** the launcher logs an error that ends with `capability CAP_SETUID is missing from the effective set.` and ends with `ExitSandbox` before the session exchange

#### Scenario: extra capability
- **WHEN** the step user is `3000:3000` and the permitted set also has `CAP_CHOWN`
- **THEN** the launcher ends with `ExitSandbox` before the session exchange

### Requirement: Child process of the step user

The launcher SHALL do each create, remove, write, bind, kill and `stepDir` read for the step user in a short-lived child with the step credential. With no step user, no child SHALL start. The child SHALL start from `/proc/self/exe` with an empty environment, a new session and no extra files. It SHALL set `no_new_privs` and `PR_SET_DUMPABLE` 0, and end after 5 seconds. The launcher SHALL use no `fchown` and no `CAP_CHOWN`.

#### Scenario: operation outside the allowlist
- **WHEN** the child gets the operation `chmod checkout 0777`
- **THEN** the child changes nothing, writes one line to standard error and ends with exit code 1

#### Scenario: environment not empty
- **WHEN** the child starts with the variable `HOME` set
- **THEN** the child does no operation and ends with exit code 1

#### Scenario: launcher without CAP_CHOWN
- **WHEN** the step user is `3000:3000` and the launcher has only `CAP_SETUID` and `CAP_SETGID`
- **THEN** the child creates each directory of the step user, and the launcher calls no `fchown`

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
- **THEN** the launcher kills the process group of the step and the step fails with the reason `the started process has another user, group or group list`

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
- **THEN** the launcher logs an error with the text `the directory of the step has another owner, mode or type`, changes no mode, and ends with `ExitSandbox` before the session exchange

#### Scenario: owner differs
- **WHEN** the new directory `home` has the owner `65532:65532`
- **THEN** the launcher ends with `ExitSandbox` before the session exchange and sends no step end

### Requirement: Step root and directory of each step

The launcher SHALL create the step root `steps-` and 26 base32 characters (128 `crypto/rand` bits) on the volume. With a step user, the volume SHALL have mode 0711 and owner 0 or the launcher, and the root mode 1733 with the launcher as owner. It SHALL check type, owner and mode with `Lstat`, and refuse a link, with `ExitSandbox`. A step user child SHALL create `s-<index>` with `mkdirat`, mode 0700, index 0 to 9999, and refuse `EEXIST`. The launcher SHALL remove the empty root at the end.

#### Scenario: volume with read for others
- **WHEN** the step user is `3000:3000` and `--secrets-dir` has mode 0755
- **THEN** the launcher ends with `ExitSandbox` before the session exchange

#### Scenario: volume owned by the step user
- **WHEN** the step user is `3000:3000` and `--secrets-dir` has mode 0711 and owner 3000
- **THEN** the launcher ends with `ExitSandbox` before the session exchange

#### Scenario: step root with a wrong mode
- **WHEN** the step root has mode 0755 or 0733 after its creation
- **THEN** the launcher ends with `ExitSandbox` before the session exchange

#### Scenario: step directory exists
- **WHEN** a step made `s-3` before the step with index 3 starts
- **THEN** the child refuses with `EEXIST`, and the step with index 3 does not start

#### Scenario: end of the phase
- **WHEN** the last step of a phase ends and its directory is removed
- **THEN** the launcher removes the empty step root

#### Scenario: directory of a step
- **WHEN** the step user is `3000:3000` and the step with index 2 starts
- **THEN** the directory `s-2` in the step root has owner `3000:3000` and mode 0700, and a child of the step user created it

#### Scenario: step index out of bound
- **WHEN** a phase has a step with index 10000
- **THEN** that step does not start, the launcher sends no step end for it, and the phase fails with the reason `the directory of the step has another owner, mode or type`

### Requirement: Removal of the directory of a step

At the end of each step, the launcher SHALL remove its directory. With a separate step user, a child with the step credential SHALL remove it with `os.Root.RemoveAll`. A failed removal SHALL start no later step. The step end of the next step, when one exists, SHALL give exit code -1 and the reason `the directory of the previous step could not be removed: <error>.` The launcher SHALL then end with `ExitSandbox`.

#### Scenario: removal fails
- **WHEN** the step user is `3000:3000` and the removal of `s-0` fails
- **THEN** the step with index 1 does not start, its step end gives the reason of the removal, and the launcher ends with `ExitSandbox`

### Requirement: Helper socket in the directory of a step

A step user child SHALL bind `helper.sock` in `s-<index>`, set mode 0600 with `fchmodat`, and send the listener to the launcher with `SCM_RIGHTS` over a `SOCK_SEQPACKET` `socketpair`. The launcher SHALL accept one message: payload `L` and one `SCM_RIGHTS` fd, no `MSG_CTRUNC`. It SHALL check the fd and the full `sun_path`, close each fd on refusal, and end with `ExitSandbox`. `EADDRINUSE` SHALL fail the step with no unlink. `--secrets-dir` SHALL have at most 55 bytes, else `ExitUsage`.

#### Scenario: volume path too long
- **WHEN** `run` gets a `--secrets-dir` of 56 bytes
- **THEN** the launcher ends with `ExitUsage` before the session exchange

#### Scenario: second message from the child
- **WHEN** the child sends a second message after the listener on the `SOCK_SEQPACKET` channel
- **THEN** the launcher refuses it, closes each received descriptor and ends with `ExitSandbox`

#### Scenario: received descriptor is not a listener
- **WHEN** the descriptor from the child is a socket that does not listen
- **THEN** the launcher ends with `ExitSandbox`

#### Scenario: node with a wrong mode after the bind
- **WHEN** `fstatat` with `AT_SYMLINK_NOFOLLOW` shows that `helper.sock` is not a socket of the step UID with mode 0600
- **THEN** the child ends with exit code 1, and the step fails

#### Scenario: two descriptors
- **WHEN** the message from the child holds two descriptors
- **THEN** the launcher closes both and ends with `ExitSandbox`

#### Scenario: abstract socket name
- **WHEN** `getsockname` of the received socket gives an abstract name
- **THEN** the launcher closes it and ends with `ExitSandbox`

#### Scenario: third user connects
- **WHEN** a process of a third UID connects to `helper.sock`
- **THEN** the connect fails with `EACCES`

### Requirement: Grammar of the child operations

The child SHALL do one operation: `mkdir`, `mkdir <s-dir> profile`, `write <s-dir> profile <file name>`, `bind <s-dir> helper.sock`, `remove`, `read` or `group`. For `write`, it SHALL check the name against `^[a-z0-9][a-z0-9._-]{0,62}$` with no `..`, read at most 64 KiB, and open with `O_EXCL|O_NOFOLLOW` through `os.Root`. Any other input SHALL end with exit code 1.

#### Scenario: second operation in one child
- **WHEN** the child gets `mkdir <s-dir> profile write <s-dir> profile a`
- **THEN** the child does no operation and ends with exit code 1

#### Scenario: content over the limit
- **WHEN** `write <s-dir> profile token` gets 65537 bytes on standard input
- **THEN** the child leaves no file and ends with exit code 1

#### Scenario: link at the file name
- **WHEN** a link exists at `<s-dir>/profile/token`
- **THEN** the child writes nothing and ends with exit code 1

### Requirement: Directory of a step in the checkout

With a separate step user, a child with the step credential SHALL resolve the `dir` of a step in the checkout with `os.Root`. A path that is not local, leaves the checkout or is not a directory SHALL fail the step. The launcher SHALL not open the checkout itself.

#### Scenario: step dir with a step user
- **WHEN** the step user is `3000:3000` and a step has `dir: app` in a checkout of mode 0700
- **THEN** the child resolves `app`, and the step runs in it as the step user

#### Scenario: step dir out of the checkout
- **WHEN** a step has `dir: ../secrets`
- **THEN** the step does not start, and its step end gives exit code -1

### Requirement: Signals to the process group of a step

With a separate step user, every kill of a step group SHALL go through a child with the step credential: end of a step, interrupt, grace kill, context end, lost claim and `checkStarted`. `ESRCH` SHALL be success. Another failure SHALL fail the step and the phase, and end the launcher with `ExitSandbox`. Signals and times SHALL not change. The launcher SHALL never reap the step process before the group kill. Its only reaper SHALL be the one of `launcher-namespace-sweep` task 2.18.

#### Scenario: group kill before the reap
- **WHEN** a step process ends and its group has a process that is still running
- **THEN** the launcher waits for the end with the pidfd of the step process, which does not reap it, keeps the step process as a zombie, kills the group, and then reaps the step process

#### Scenario: group kill of a running step
- **WHEN** a step still runs at a timeout, a cancel, a stop signal, the grace kill, the end of the context, a lost claim or `checkStarted`
- **THEN** the unreaped leader keeps the PGID, and the launcher kills the group directly, with no wait and no reap before the kill

#### Scenario: timeout of a step of the step user
- **WHEN** a step of the step user `3000:3000` runs past its timeout
- **THEN** a child sends `SIGINT` and then `SIGKILL` to the process group, and the step end gives the timeout

#### Scenario: group kill refused
- **WHEN** the signal to the process group of a step fails with `EPERM`
- **THEN** the step and the phase fail, the step end gives the reason `the launcher could not signal the process group of the step: operation not permitted.`, and the launcher ends with `ExitSandbox`

#### Scenario: background process of a step
- **WHEN** a step of the step user runs `sleep 1000 &` and ends
- **THEN** the launcher kills the process group, and the next step does not see the `sleep` process

#### Scenario: group already gone
- **WHEN** the kill at the end of a step gets `ESRCH`
- **THEN** the kill counts as success, and the next step starts

### Requirement: Places without a step user

The `process` coordinator and the Kubernetes coordinator SHALL start the launcher with no `--step-uid` and no `--step-gid`. Their steps SHALL run as the launcher user.

#### Scenario: process sandbox
- **WHEN** the `process` coordinator starts a launcher
- **THEN** the command line of the launcher has no `--step-uid` and no `--step-gid`

### Requirement: Record of the user of a step

When the session has a step user, the step end SHALL carry `runAs` with the `uid` and the `gid` of the step, each from 0 to 4294967294, and the launcher SHALL NOT send `runAs` when the session has no step user. A step with no stored `runAs` SHALL show `"runAs": null` in the job API.

#### Scenario: job API shows the user
- **WHEN** a step ran as `3000:3000` and an operator reads the job
- **THEN** the step in `GET /api/dustpan/v1/namespaces/acme/jobs/<job_id>` holds `"runAs": {"uid": 3000, "gid": 3000}`

#### Scenario: step with no record of its user
- **WHEN** a step has no step end and an operator reads the job
- **THEN** the step holds `"runAs": null`, not `{"uid": 0, "gid": 0}`

### Requirement: Server check of the user of a step

For a session with a step user, the server SHALL refuse a step end with no `runAs`, a bad value, or a `runAs` other than the step user of the session. For a session with no step user, the server SHALL accept a step end with no `runAs` and SHALL refuse a step end with `runAs`. Each refusal SHALL be status 400 with error code `invalid`, and the audit entry `runner.step.end-refused` with outcome denied.

#### Scenario: step end without runAs for a step user
- **WHEN** the session has the step user `3000:3000` and a launcher sends a step end with no `runAs`
- **THEN** the server answers 400 with error code `invalid`, stores no step end, and writes `runner.step.end-refused` with outcome denied

#### Scenario: step end without runAs for the launcher user
- **WHEN** the session has no step user and a launcher sends a step end with no `runAs`
- **THEN** the server stores the step end, and the step in the job API holds `"runAs": null`

#### Scenario: runAs from a session with no step user
- **WHEN** the session has no step user and a step end carries `"runAs": {"uid": 0, "gid": 0}`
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

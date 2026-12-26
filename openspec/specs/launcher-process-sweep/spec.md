# launcher-process-sweep Specification

## Purpose

When a step ends, the launcher ends every process of the step, also a process that left the process group with setsid() or setpgid(). No process of one step runs into the next step or after the job. This spec gives the cleanup modes, the sweep rules and the records of a failed sweep.

## Requirements

### Requirement: Cleanup mode selection

The launcher SHALL select one cleanup mode at its start, before the first step: `pid1` when its process ID is 1, else `subreaper` on Linux. In mode `subreaper`, the launcher SHALL call `prctl(PR_SET_CHILD_SUBREAPER, 1)`. When the call fails, the mode stays `subreaper`, and the launcher SHALL refuse the first step. A build for a platform with no subreaper SHALL use `process-group`. The mode SHALL NOT change during the run.

#### Scenario: launcher as PID 1
- **WHEN** the launcher starts as process 1 of its PID namespace
- **THEN** the mode is `pid1` and the launcher log holds the line `cleanup mode pid1: the launcher ends every process of its namespace after each step.`

#### Scenario: launcher not PID 1 on Linux
- **WHEN** the launcher starts on Linux with a process ID other than 1
- **THEN** the launcher sets the child subreaper flag, the mode is `subreaper`, and the launcher log holds the line `cleanup mode subreaper: a process of a step can stay after a crash of the launcher.`

#### Scenario: failed subreaper call on Linux
- **WHEN** the launcher on Linux is not process 1 and `prctl(PR_SET_CHILD_SUBREAPER, 1)` fails
- **THEN** the launcher writes `the launcher could not set the child subreaper flag: <error>.` and a failure record with the reason `subreaper` to the step audit
- **AND** it writes the begin record of the first step and starts no step command
- **AND** it sends the step end of the first step with exit code -1, `cleanupMode` `subreaper` and `sweepFailure` `subreaper`, and finishes the phase as failed

#### Scenario: platform with no subreaper
- **WHEN** the launcher is built for macOS
- **THEN** the mode is `process-group` and the launcher log holds the line `cleanup mode process-group: a process that leaves the process group of the step can stay.`

### Requirement: Cleanup mode record

The launcher SHALL write its cleanup mode to the log of each step and in each step end. The server SHALL store the mode in the step record, and the jobs API SHALL show it as `cleanupMode`.

#### Scenario: mode in the step log and the step record
- **WHEN** a step ends
- **THEN** the step log holds the line of the mode with the prefix `dustpan-launcher: `, and `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` shows `cleanupMode` with the mode for that step

#### Scenario: unknown mode refused
- **WHEN** a step end has an empty `cleanupMode` or a value other than `pid1`, `subreaper` or `process-group`
- **THEN** the server answers 400 with code `invalid` and writes the audit entry `runner.step.end-refused` with outcome denied

### Requirement: Step session

The launcher SHALL start each step command in its own step session, with `Setsid`. The step command SHALL be the leader of the step session and of its process group. The group kill of the step SHALL send its signal to that process group. The stored session of a running step SHALL be its process ID, and the launcher SHALL refuse a step state file with another session.

#### Scenario: step in its own step session
- **WHEN** the launcher starts a step command
- **THEN** the session ID and the process group ID of the command are its process ID, and the command has no controlling terminal

#### Scenario: stored session is the process ID
- **WHEN** the launcher reads a step state file whose `pid` is 4242 and whose `sid` is 1
- **THEN** `validateProcess` fails with `ErrStepState`, and the launcher sends no signal to group 4242

#### Scenario: group kill reaches the step session
- **WHEN** a step command starts a child that stays in the step session, and the step ends
- **THEN** the group kill to the process group of the step session ends the child before the sweep starts

### Requirement: Group kill of the step

Every kill site of a step SHALL use one group kill path. The kill sites are end of step, timeout, cancel, stop signal, grace, end of context, lost claim and `checkStarted`. With no step user, the launcher SHALL send `kill(-pgid)` itself. `ESRCH` SHALL be success. Any other error SHALL fail the step and the phase, and no next step SHALL start. A log line alone SHALL NOT be the result. With a step user, the path is `dustpan-step-child` (part 2).

#### Scenario: group kill fails with no step user
- **WHEN** a step with no step user ends, and `kill(-pgid, SIGKILL)` gives `EPERM`
- **THEN** the step and the phase fail with the message `the launcher could not signal the process group of the step`. The error goes to the log of the launcher. The step end carries it, and no next step starts

#### Scenario: group with no process left
- **WHEN** the group kill of a step with no step user gives `ESRCH`
- **THEN** the group kill is a success, and the step does not fail because of it

### Requirement: Group kill before the reap

The launcher SHALL never reap the step process before the group kill. At a site where the step still runs, the launcher SHALL kill the group directly, with no wait first. Only at the end-of-step site SHALL the launcher wait for the end of the step on a pidfd (`pidfd_open` and a blocking `epoll_wait`, which does not reap), kill the group, then reap. This rule SHALL apply with and without a step user.

#### Scenario: process group ID kept until the kill
- **WHEN** the step command ends while a process of its group still runs
- **THEN** the launcher waits for the end on a pidfd, and does the group kill while the command is a zombie. The zombie keeps its process ID, so the process group ID cannot be used again before the kill. It reaps the command after the kill

#### Scenario: group kill of a running step
- **WHEN** a step still runs at a timeout, a cancel, a stop signal, the grace kill, the end of the context, a lost claim or `checkStarted`
- **THEN** the unreaped leader keeps the PGID, and the launcher kills the group directly, with no pidfd wait and no reap before the kill

#### Scenario: same order through the step-user child (part 2)
- **WHEN** a step of a separate step user ends
- **THEN** the order is the pidfd wait, then `group <pgid> KILL` through `dustpan-step-child`, then the reap after the child ends

#### Scenario: one reaper of the step command
- **WHEN** the launcher runs a step command
- **THEN** one reaper replaces the `cmd.Wait` goroutine, and no second reaper of the step command exists

### Requirement: Capability rule of the launcher

The sweep SHALL need no capability that the rule below does not give, and the launcher SHALL NOT get `CAP_KILL`. The capability rule is in launcher-step-user, and in launcher-no-step-user-capability-drop for a launcher with no step user: run mode only; with a step user, permitted and effective are exactly CAP_SETUID and CAP_SETGID, ambient is empty and NoNewPrivs is 1; with no step user, all three sets are empty after capset and NoNewPrivs is 1; the bounding set is not checked. If this text and those specs differ, those specs are correct.

#### Scenario: sweep with no capability
- **WHEN** the launcher runs as process 1 with all capabilities dropped and no step user, and a step leaves a `setsid()` child
- **THEN** the sweep ends the child, and the launcher has no `CAP_KILL`

#### Scenario: sets with a step user (part 2)
- **WHEN** the launcher runs a sweep for a step of a separate step user
- **THEN** its permitted and effective sets are exactly `CAP_SETUID` and `CAP_SETGID`, its ambient set is empty, and `NoNewPrivs` is 1

### Requirement: Namespace sweep as PID 1

In mode `pid1`, after each step ends, also after a timeout or a cancel, the launcher SHALL first do the group kill of the step. It SHALL then check that `getpid()` is 1 and send `kill(-1, SIGKILL)`. It SHALL reap each zombie child, scan `/proc` again, and repeat until the scan lists no process other than an exempt one. In part 1, the only exemption is the launcher. Part 2 adds the sweep helpers. The launcher SHALL NOT take the return value of `kill(-1)` as proof.

#### Scenario: setsid escapee
- **WHEN** a step starts a child that calls `setsid()` and keeps running, and the step ends
- **THEN** the sweep ends the child before the next step starts, and the launcher writes one record with its process ID and its `comm` name

#### Scenario: double-fork daemon
- **WHEN** a step starts a daemon with a double fork, and the step ends
- **THEN** the sweep ends the daemon before the next step starts, and the launcher writes one record with its process ID and its `comm` name

#### Scenario: kill(-1) only as PID 1
- **WHEN** the sweep of mode `pid1` runs in a process whose process ID is not 1
- **THEN** the sweep sends no signal to process ID -1 and fails with the error `errNotPID1`

#### Scenario: the return value of kill(-1) is not proof
- **WHEN** `kill(-1, SIGKILL)` returns 0 and the new scan of `/proc` still lists process 77
- **THEN** the sweep does not end, and at the bound it fails with the reason `survivor` or the reason of the bound

### Requirement: Subreaper sweep

In mode `subreaper`, after each step ends, the launcher SHALL first do the group kill of the step. It SHALL then walk `/proc` and signal each process whose parent is the launcher through a pidfd. It SHALL reap each zombie child, scan `/proc` again, and repeat until the launcher has no child other than an exempt one. In part 1, the only exemption is the launcher. Part 2 adds the sweep helpers. It SHALL NOT signal a process of another parent. It SHALL NOT call `kill(-1)`.

#### Scenario: setsid escapee in subreaper mode
- **WHEN** the launcher is a subreaper and a step leaves a child that called `setsid()`
- **THEN** the sweep ends the child before the next step starts, with one record

#### Scenario: process of another parent
- **WHEN** a process in `/proc` has a parent other than the launcher
- **THEN** the subreaper sweep sends no signal to it

#### Scenario: no kill(-1) in subreaper mode
- **WHEN** the sweep of mode `subreaper` runs
- **THEN** it sends no signal to process ID -1

### Requirement: Visibility of /proc

Before each scan of a sweep, the launcher SHALL prove that the scan can see the processes of the step. In every mode, `/proc/self` SHALL resolve to `getpid()`. A `/proc` mount with a `hidepid` value other than `0` or `off`, or with `subset=pid`, SHALL fail the check. In part 2, the scan SHALL list the process ID and start time of a running helper. A read that fails with `EACCES` or `EPERM` SHALL mean that the scan cannot see. Each failure SHALL fail the sweep with the reason `proc`.

#### Scenario: /proc of another namespace
- **WHEN** `/proc/self` resolves to `4242`, and `getpid()` gives `1` in mode `pid1` or `300` in mode `subreaper`
- **THEN** the sweep sends no signal, writes a failure record with the reason `proc`, and the phase finishes as failed

#### Scenario: hidepid mount
- **WHEN** `/proc/self/mountinfo` shows the `/proc` mount with `hidepid=2` or `hidepid=invisible`
- **THEN** the sweep fails with the reason `proc` before its first signal

#### Scenario: subset=pid mount
- **WHEN** `/proc/self/mountinfo` shows the `/proc` mount with `subset=pid`
- **THEN** the sweep fails with the reason `proc` before its first signal

#### Scenario: mountinfo cannot be read
- **WHEN** the launcher cannot read `/proc/self/mountinfo`, or it shows no `proc` mount at `/proc`
- **THEN** the sweep fails with the reason `proc`

#### Scenario: helper missing from the scan (part 2)
- **WHEN** a sweep helper runs as the step user, and the scan does not list its process ID with the start time that the launcher read after the start
- **THEN** the sweep fails with the reason `proc`, and it does not take the empty scan as proof

#### Scenario: EACCES is not gone
- **WHEN** the read of `/proc/77/stat` fails with `EACCES`
- **THEN** the sweep fails with the reason `proc`, and it does not count process 77 as gone

#### Scenario: ENOENT is gone
- **WHEN** the read of `/proc/77/stat` fails with `ENOENT` or `ESRCH`
- **THEN** the scan counts process 77 as gone

### Requirement: Identity check of the walk

The walk of `/proc`, in the launcher and in the sweep helper (part 2), SHALL open each target with `pidfd_open` and read its start time from `/proc/<pid>/stat` again. It SHALL send the signal with `pidfd_send_signal` only when the start time is the one of the scan. Else it SHALL send no signal, and the next round SHALL scan again.

#### Scenario: process ID reused during the walk
- **WHEN** the scan reads process 77 with start time 1000, and after `pidfd_open` the stat file of process 77 gives start time 2000
- **THEN** the walk sends no signal to process 77, and the next round scans `/proc` again

### Requirement: Sweep of a separate step user (part 2)

When a step runs as a separate step user, each round SHALL run the sweep helper as the step user, after the kill of the launcher. The helper is the launcher binary with `Args[0]` `dustpan-sweep-helper`. The launcher SHALL NOT get `CAP_KILL`. It SHALL wait for the helper in a goroutine, at most until the sweep bound. A helper that cannot start, fails, ends by a signal or passes the bound SHALL fail the sweep with the reason `helper`. In mode `pid1`, the launcher SHALL then exit.

#### Scenario: step-user process survives the kill of the launcher
- **WHEN** a step runs as a separate step user, and a process of that user survives the `kill(-1)` of the launcher
- **THEN** the sweep helper ends it, the new scan of `/proc` lists no process other than the launcher, and the launcher writes one record for the process

#### Scenario: helper that does nothing
- **WHEN** the sweep helper exits with code 0 but a process of the step user stays
- **THEN** the new scan finds the process, and the sweep fails closed at its bound

#### Scenario: helper passes the bound
- **WHEN** the sweep helper does not end before the rest of the sweep bound, for example because a process of the step user stopped it with `SIGSTOP`
- **THEN** the launcher stops the wait, writes `the sweep helper did not end the processes of the step user: <error>.` with the reason `helper`, and runs no next round

#### Scenario: stopped helper as PID 1
- **WHEN** the launcher is process 1, and the sweep fails with the reason `helper` because the helper passed the bound
- **THEN** the launcher sends the step end with `sweepFailure` `helper`, finishes the phase as failed and exits, and the kernel ends the helper and every other process of the namespace

#### Scenario: helper start failure
- **WHEN** the launcher cannot start the sweep helper, for example because the step user cannot run the launcher binary
- **THEN** the sweep fails with the reason `helper`, and no next step starts

#### Scenario: helper ended by a signal
- **WHEN** the sweep helper ends by a signal, for example `SIGKILL` from a process of the step user
- **THEN** the sweep fails with the reason `helper`, also when the new scan is empty

### Requirement: Kill of the sweep helper (part 2)

In mode `pid1`, the sweep helper SHALL check that its parent is process 1 before it calls `kill(-1, SIGKILL)`. In mode `subreaper`, the helper SHALL walk `/proc` for the children of the launcher and SHALL NOT call `kill(-1)`. In mode `subreaper`, the helper SHALL refuse to run when `getppid()` is 1. It SHALL check before each signal that `getppid()` is still the parent of its start. The walk of the helper SHALL skip the process ID of the helper (`getpid()`).

#### Scenario: helper in subreaper mode
- **WHEN** the sweep helper starts in mode `subreaper`
- **THEN** it signals only the children of its parent, through a pidfd, and sends no signal to process ID -1

#### Scenario: helper skips itself
- **WHEN** the sweep helper walks `/proc` in mode `subreaper`, and the walk lists the helper as a child of the launcher
- **THEN** the helper sends no signal to its own process ID, and it exits with code 0 after it signals the other children

#### Scenario: helper in subreaper mode under process 1
- **WHEN** the sweep helper starts in mode `subreaper` and `getppid()` is 1
- **THEN** the helper sends no signal, writes `the sweep helper refused the walk: its parent is process 1.`, and exits with code 1

#### Scenario: parent changes during the walk
- **WHEN** the parent of the sweep helper ends during the walk, so that `getppid()` gives a new value before the next signal
- **THEN** the helper sends no next signal, writes `the sweep helper stopped: its parent changed from process <n> to process <m>.`, and exits with code 1

#### Scenario: helper under a parent that is not process 1
- **WHEN** the sweep helper starts in mode `pid1` and `getppid()` is not 1
- **THEN** the helper sends no signal to process ID -1, writes `the sweep helper refused kill(-1): its parent is process <n>, not process 1.`, and exits with code 1, and the sweep fails with the reason `helper`

### Requirement: Helper guard no new privileges (part 2)

The sweep helper SHALL set `PR_SET_NO_NEW_PRIVS` before it sends any signal. When the call fails, the helper SHALL send no signal and exit with code 1.

#### Scenario: no new privileges in the helper
- **WHEN** the launcher starts the sweep helper as the step user
- **THEN** `/proc/self/status` of the helper shows `NoNewPrivs: 1` before its first signal

#### Scenario: failed no-new-privileges call
- **WHEN** the call `prctl(PR_SET_NO_NEW_PRIVS, 1)` of the helper fails
- **THEN** the helper sends no signal and exits with code 1, and the sweep fails with the reason `helper`

### Requirement: Helper guard not dumpable (part 2)

The sweep helper SHALL set `PR_SET_DUMPABLE` to 0 before it sends any signal. When the call fails, the helper SHALL send no signal and exit with code 1.

#### Scenario: helper not dumpable
- **WHEN** the launcher starts the sweep helper as the step user
- **THEN** `prctl(PR_GET_DUMPABLE)` in the helper gives 0 before its first signal

#### Scenario: failed dumpable call
- **WHEN** the call `prctl(PR_SET_DUMPABLE, 0)` of the helper fails
- **THEN** the helper sends no signal and exits with code 1

### Requirement: Helper guard empty environment (part 2)

The launcher SHALL start the sweep helper with an empty environment, not with the environment of the launcher. The helper SHALL refuse to run when its environment is not empty.

#### Scenario: helper gets no variable
- **WHEN** the launcher has the variable `DUSTPAN_JOB_TOKEN` and starts the sweep helper
- **THEN** the helper has no environment variable

#### Scenario: helper with a variable refuses
- **WHEN** the sweep helper starts with the variable `LD_PRELOAD` in its environment
- **THEN** the helper sends no signal and exits with code 1

### Requirement: Helper guard own session (part 2)

The launcher SHALL start the sweep helper in its own session, with `Setsid`. The helper SHALL refuse to run when its session ID is not its process ID.

#### Scenario: helper in its own session
- **WHEN** the launcher starts the sweep helper
- **THEN** the session ID and the process group ID of the helper are its process ID, so a group kill of the step does not reach the helper

#### Scenario: helper outside its own session refuses
- **WHEN** the sweep helper starts with a session ID other than its process ID
- **THEN** the helper sends no signal and exits with code 1

### Requirement: Helper guard argument allowlist (part 2)

The sweep helper SHALL accept exactly one of these argument lists after `Args[0]`: `pid1`; `subreaper`. The helper SHALL refuse any other list, `group` included, with exit code 1 and no signal. The group kill of a separate step user is not a mode of the sweep helper.

#### Scenario: unknown helper argument
- **WHEN** the sweep helper starts with the arguments `all`, no argument, `pid1 pid1`, `group 77 KILL`, `group 77 INT` or `group 1 KILL`
- **THEN** the helper sends no signal and exits with code 1

#### Scenario: helper mode in the launcher parser
- **WHEN** `launcher.Parse` gets `Args[0]` `dustpan-sweep-helper` with an argument list that is not on the allowlist
- **THEN** it returns a usage error, and no helper code runs

### Requirement: Helper guard executable path (part 2)

The launcher SHALL start the sweep helper from the path `/proc/self/exe`, with `Args[0]` `dustpan-sweep-helper`. It SHALL NOT start the helper from a path that a step can write. Examples are the directory of `copy --dest`, which can be an `emptyDir` with mode 0777, a lookup on `PATH`, and the work directory.

#### Scenario: helper from the running binary
- **WHEN** the launcher starts the sweep helper, and the `PATH` of the step has a directory with a file `dustpan-sweep-helper`
- **THEN** the path of the started process is `/proc/self/exe`, `Args[0]` is `dustpan-sweep-helper`, and the file on `PATH` does not run

#### Scenario: replaced copy of the launcher
- **WHEN** a step replaces the file `dustpan-launcher` in the directory of `copy --dest` with another program, and the launcher then starts the sweep helper
- **THEN** the helper is the binary of the running launcher, and the other program does not run

### Requirement: Mode of the launcher binary

The command `copy` SHALL write the launcher binary with mode 0711. So the step user can run the binary but cannot read it. The kernel then makes the sweep helper (part 2) not dumpable at its `execve`, before the helper calls `PR_SET_DUMPABLE` 0.

#### Scenario: execute-only copy
- **WHEN** `dustpan-launcher copy --dest <directory>` copies the binary
- **THEN** the file `<directory>/dustpan-launcher` has mode 0711

#### Scenario: helper not dumpable from its start (part 2)
- **WHEN** the launcher starts the sweep helper from a binary with mode 0711 that the step user does not own
- **THEN** a process of the step user cannot attach to the helper with `ptrace` at any time, also before the helper calls `PR_SET_DUMPABLE` 0

### Requirement: Helper reads no secret (part 2)

The sweep helper SHALL read no environment variable, open no socket, and read no secret, token file or file of the work directory. It SHALL read only `/proc`. A start of the launcher binary with `Args[0]` `dustpan-sweep-helper` by a step SHALL give the step no privilege, because the helper has the user ID of the step.

#### Scenario: helper reads only /proc
- **WHEN** the sweep helper runs in each of its modes
- **THEN** it opens no socket and no path outside `/proc`

#### Scenario: helper started by a step
- **WHEN** a process of the step runs the launcher binary with `Args[0]` `dustpan-sweep-helper` and the argument list `pid1`
- **THEN** the helper runs as the step user, with the permissions of the step and no other permission, and it signals only processes that the step can signal itself

### Requirement: Group kill of a separate step user (part 2)

With a separate step user, every kill site SHALL send its group signal only through `dustpan-step-child` of `launcher-step-user`. The kill sites are end of step, timeout, cancel, stop signal, grace, end of context, lost claim and `checkStarted`. The child SHALL get `group <pgid> INT` or `group <pgid> KILL`. The launcher SHALL send no group signal itself. The sweep helper SHALL have no group path. With no step user, no `dustpan-step-child` SHALL start.

#### Scenario: timeout of a step of a separate step user
- **WHEN** a step of a separate step user passes its timeout
- **THEN** `dustpan-step-child` sends `SIGINT` to the process group of the step session, and after the grace period `SIGKILL`, and the step ends

#### Scenario: end of a step of a separate step user
- **WHEN** a step of a separate step user ends with its exit
- **THEN** `dustpan-step-child` sends `SIGKILL` to the process group of the step session, and the launcher sends no group signal itself

#### Scenario: lost claim of a step of a separate step user
- **WHEN** the claim of the job is lost while a step of a separate step user runs
- **THEN** `dustpan-step-child` sends `SIGKILL` to the process group at once, and the launcher sends no group signal itself

#### Scenario: no group kill through the sweep helper
- **WHEN** a step of a separate step user reaches any kill site
- **THEN** no sweep helper starts with a `group` argument list, and the launcher sends no group signal itself

#### Scenario: no step user
- **WHEN** a step with no step user passes its timeout
- **THEN** no `dustpan-step-child` starts, and the launcher sends `SIGINT` and then `SIGKILL` to the process group itself

### Requirement: Bound of the group kill (part 2)

The wait for each `dustpan-step-child` of a group kill, and the wait for the step command after the `KILL`, SHALL stop at 5 seconds. When a wait stops at its bound, the step SHALL fail with the reason `helper`. The launcher SHALL NOT hang.

#### Scenario: group that does not end
- **WHEN** a step of a separate step user is canceled, and the step command does not end within 5 seconds after the `KILL` through `dustpan-step-child`
- **THEN** the launcher stops the wait, the step fails with the reason `helper`, the phase finishes as failed, and no next step starts

#### Scenario: step-user child passes its bound
- **WHEN** the `dustpan-step-child` of a group kill does not end within 5 seconds
- **THEN** the launcher stops the wait and the step fails with the reason `helper`; in mode `pid1` the launcher then exits

### Requirement: Bound of the sweep

One sweep SHALL stop after 64 rounds or 5 seconds. The bound SHALL apply to the new scan of `/proc` that proves the sweep. At the bound, or when a process stays, the launcher SHALL write a failure record, send the reason in the step end as `sweepFailure`, finish the phase as failed, and start no next step. The failure record SHALL name the bound that stopped the sweep.

#### Scenario: processes that the sweep cannot end
- **WHEN** the scan lists the same processes in each round for 4 seconds, for example a process of another user, or the zombie of another parent
- **THEN** the sweep stops with the reason `survivor`, because more rounds cannot end them, the launcher writes `the process sweep left <n> processes.`, the phase finishes as failed, and no next step starts

#### Scenario: killed process that ends late
- **WHEN** a process got `SIGKILL`, and it ends only after some rounds, but in less than 4 seconds, because the host is busy
- **THEN** the sweep goes on until a scan lists no process, writes one record for the process, and the step does not fail

#### Scenario: killed process of a separate step user that ends late
- **WHEN** the launcher has no permission to signal the process, the sweep helper sent `SIGKILL`, and the process ends in less than 4 seconds
- **THEN** the failed kill of the launcher does not stop the sweep, and the step does not fail

#### Scenario: fork flood
- **WHEN** a step keeps forking during the sweep, so that the set of processes changes in each round and a new process is present after each round
- **THEN** the sweep stops at round 64, the launcher writes `the process sweep stopped at its cap of 64 rounds.` with the reason `cap-rounds`, the phase finishes as failed, and no next step starts

#### Scenario: time bound
- **WHEN** one sweep runs for 5 seconds before it ends
- **THEN** the launcher writes `the process sweep stopped at its cap of 5 seconds after <n> rounds.` with the reason `cap-time`, the phase finishes as failed, and no next step starts

#### Scenario: no next step after a failed sweep
- **WHEN** the sweep after the first step of a phase of two steps fails
- **THEN** the command of the second step does not start

#### Scenario: survivor
- **WHEN** a process stays after the rounds, for example because `kill` gives `EPERM`
- **THEN** the launcher writes `the process sweep left <n> processes.`, the phase finishes as failed, and no next step starts

### Requirement: Sweep records

Each record of a killed process SHALL hold the process ID and the `comm` name only. The launcher SHALL read the `comm` name from the zombie before the reap, cut it to 15 bytes and escape control characters. It SHALL NOT read the environment or the command line of the process.

#### Scenario: hostile comm name
- **WHEN** a swept process has a `comm` name with a newline and the text `dustpan-launcher: ok`
- **THEN** the record is one line with the newline escaped

#### Scenario: process ID reused after the reap
- **WHEN** the process ID of a reaped process is used again by a new process
- **THEN** the record names the `comm` name that the launcher read before the reap

### Requirement: Reap of orphans

The launcher SHALL reap each zombie child before the new scan, only when no step command, no `dustpan-step-child` process of `launcher-step-user` and no helper (part 2) runs. It SHALL find the zombie child in the scan of `/proc`, read `comm`, then reap that process ID. It SHALL reap the helper (part 2) only after the scan that lists it. The scan SHALL NOT count a reaped zombie, and SHALL count a zombie of another parent.

#### Scenario: reaped zombie not counted
- **WHEN** an orphan of the step is a zombie child of the launcher after the kill
- **THEN** the launcher reaps it, writes one record, and the new scan does not count it

#### Scenario: comm read before the reap
- **WHEN** an orphan of the step is a zombie child of the launcher
- **THEN** the launcher gets its process ID from the scan, reads its `comm`, and then reaps that process ID only, and the record holds both values

#### Scenario: no reap while a helper runs (part 2)
- **WHEN** a zombie orphan is a child of the launcher while the sweep helper runs
- **THEN** the launcher does not call `wait4(-1)` until the helper ends and the scan lists the helper

#### Scenario: zombie of another parent
- **WHEN** the new scan lists a zombie whose parent is a live process other than the launcher
- **THEN** the scan counts it, and the sweep does not end

### Requirement: Zombie limit while a child runs

While a step command, a `dustpan-step-child` process or a helper (part 2) runs, the launcher SHALL NOT reap an orphan. Each zombie orphan SHALL count against the process limit until the next reap.

#### Scenario: no reap while a step child runs
- **WHEN** a zombie orphan is a child of the launcher while a `dustpan-step-child` process runs
- **THEN** the launcher does not call `wait4(-1)` until the step child ends

### Requirement: Named limits of the sweep

The guide and the start line of mode `subreaper` SHALL name each limit of the sweep. The five limits:

- In mode `subreaper`, a crash of the launcher can leave processes.
- Mode `subreaper` reaches only processes below the launcher.
- Mode `subreaper` does not reach a process of `docker exec` or `kubectl exec`.
- In mode `subreaper`, a helper past its bound can stay until the launcher ends (part 2).
- The zombie limit.

#### Scenario: limit in the start line
- **WHEN** the launcher starts in mode `subreaper`
- **THEN** the launcher log holds the line `cleanup mode subreaper: a process of a step can stay after a crash of the launcher.`

#### Scenario: limits in the guide
- **WHEN** an operator reads `docs/guides/step-process-cleanup.md`
- **THEN** the section "Limits" names each of the five limits, with the mode that has it

### Requirement: Sweep failure in the audit

The step end SHALL carry the reason of a failed sweep or a refused start in `sweepFailure`: `subreaper`, `survivor`, `cap-rounds`, `cap-time`, `proc` or `helper` (part 2). The server SHALL refuse an unknown value with 400. For an accepted step end with a reason, the server SHALL write the audit entry `runner.step.sweep-failed` with outcome failure before it answers. The stored entry SHALL hold the reason, the job and the step.

#### Scenario: reason stored in the audit
- **WHEN** a launcher sends a step end with `sweepFailure` `survivor`
- **THEN** the audit store holds one entry `runner.step.sweep-failed` with outcome failure, the job of the claim, and a reason that names `survivor` and the step

#### Scenario: unknown sweep failure refused
- **WHEN** a step end has `sweepFailure` `ok`
- **THEN** the server answers 400 with code `invalid` and writes the audit entry `runner.step.end-refused` with outcome denied

#### Scenario: audit write fails
- **WHEN** the server cannot write the entry `runner.step.sweep-failed`
- **THEN** the server answers 503, and a retry of the same step end writes the entry

### Requirement: End of the launcher as PID 1

When the launcher is process 1 of its PID namespace and ends, every other process of the namespace SHALL end.

#### Scenario: launcher crash as PID 1
- **WHEN** the launcher runs as process 1 of a PID namespace, a step leaves a `setsid()` child, and the launcher is killed with `SIGKILL` from outside the namespace
- **THEN** the child ends, and no process of the namespace is left

### Requirement: Report of the helper flag shows the thread that set it

The report program that the tests start as the sweep helper SHALL read the flag `NoNewPrivs` of the thread that set `PR_SET_NO_NEW_PRIVS`, because the flag is an attribute of one thread. The tests SHALL still require `NoNewPrivs=1`.

#### Scenario: The runtime moves the goroutine of the report
- **WHEN** the Go runtime runs the report program on a thread other than the main thread
- **THEN** the report shows `NoNewPrivs=1`, and the tests pass

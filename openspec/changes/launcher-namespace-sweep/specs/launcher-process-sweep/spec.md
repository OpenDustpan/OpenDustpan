## ADDED Requirements

### Requirement: Cleanup mode selection

The launcher SHALL select one cleanup mode at its start, before the first step: `pid1` when its process ID is 1, else `subreaper` when `prctl(PR_SET_CHILD_SUBREAPER, 1)` succeeds. On Linux, when the call fails, the launcher SHALL refuse the first step. A build for a platform with no subreaper SHALL use `process-group`. The mode SHALL NOT change during the run.

#### Scenario: launcher as PID 1
- **WHEN** the launcher starts as process 1 of its PID namespace
- **THEN** the mode is `pid1` and the launcher log holds the line `cleanup mode pid1: the launcher ends every process of its namespace after each step.`

#### Scenario: launcher not PID 1 on Linux
- **WHEN** the launcher starts on Linux with a process ID other than 1
- **THEN** the launcher sets the child subreaper flag, the mode is `subreaper`, and the launcher log holds the line `cleanup mode subreaper: a process of a step can stay after a crash of the launcher.`

#### Scenario: failed subreaper call on Linux
- **WHEN** the launcher on Linux is not process 1 and `prctl(PR_SET_CHILD_SUBREAPER, 1)` fails
- **THEN** the launcher writes `the launcher could not set the child subreaper flag: <error>.`, writes a failure record with the reason `subreaper` to the step audit, sends the step end of the first step with `sweepFailure` `subreaper`, finishes the phase as failed, and starts no step command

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

### Requirement: Namespace sweep as PID 1

In mode `pid1`, after each step ends, also after a timeout or a cancel, the launcher SHALL first send `SIGKILL` to the process group of the step. It SHALL then check that `getpid()` is 1 and send `kill(-1, SIGKILL)`. It SHALL reap each zombie child and scan `/proc` again. It SHALL repeat these rounds until the scan lists no process other than the launcher. The launcher SHALL NOT take the return value of `kill(-1)` as proof.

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

In mode `subreaper`, after each step ends, the launcher SHALL first send `SIGKILL` to the process group of the step. It SHALL then walk `/proc` and signal each process whose parent is the launcher through a pidfd. It SHALL reap each zombie child, scan `/proc` again, and repeat until the launcher has no child other than its helpers. It SHALL NOT signal a process whose parent is another process. It SHALL NOT call `kill(-1)`.

#### Scenario: setsid escapee in subreaper mode
- **WHEN** the launcher is a subreaper and a step leaves a child that called `setsid()`
- **THEN** the sweep ends the child before the next step starts, with one record

#### Scenario: process of another parent
- **WHEN** a process in `/proc` has a parent other than the launcher
- **THEN** the subreaper sweep sends no signal to it

#### Scenario: no kill(-1) in subreaper mode
- **WHEN** the sweep of mode `subreaper` runs
- **THEN** it sends no signal to process ID -1

### Requirement: Identity check of the walk

The walk of `/proc`, in the launcher and in the sweep helper, SHALL open each target with `pidfd_open` and read its start time from `/proc/<pid>/stat` again. It SHALL send the signal with `pidfd_send_signal` only when the start time is the one of the scan. Else it SHALL send no signal, and the next round SHALL scan again.

#### Scenario: process ID reused during the walk
- **WHEN** the scan reads process 77 with start time 1000, and after `pidfd_open` the stat file of process 77 gives start time 2000
- **THEN** the walk sends no signal to process 77, and the next round scans `/proc` again

### Requirement: Sweep of a separate step user

When a step runs as a separate step user, each round of the sweep SHALL run the sweep helper as the step user, after the kill of the launcher, and wait for its end. The helper SHALL be the launcher binary with the base name `dustpan-sweep-helper`. The launcher SHALL NOT get `CAP_KILL`. A helper that cannot start, exits with a code other than 0, or passes its timeout SHALL fail the sweep with the reason `helper`.

#### Scenario: step-user process survives the kill of the launcher
- **WHEN** a step runs as a separate step user, and a process of that user survives the `kill(-1)` of the launcher
- **THEN** the sweep helper ends it, the new scan of `/proc` lists no process other than the launcher, and the launcher writes one record for the process

#### Scenario: helper that does nothing
- **WHEN** the sweep helper exits with code 0 but a process of the step user stays
- **THEN** the new scan finds the process, and the sweep fails closed at its bound

### Requirement: Kill of the sweep helper

In mode `pid1`, the sweep helper SHALL check that its parent is process 1 before it calls `kill(-1, SIGKILL)`. In mode `subreaper`, the helper SHALL walk `/proc` for the children of the launcher and SHALL NOT call `kill(-1)`.

#### Scenario: helper in subreaper mode
- **WHEN** the sweep helper starts in mode `subreaper`
- **THEN** it signals only the children of its parent, through a pidfd, and sends no signal to process ID -1

#### Scenario: helper under a parent that is not process 1
- **WHEN** the sweep helper starts in mode `pid1` and `getppid()` is not 1
- **THEN** the helper sends no signal to process ID -1, writes `the sweep helper refused kill(-1): its parent is process <n>, not process 1.`, and exits with code 1, and the sweep fails with the reason `helper`

### Requirement: Bound of the sweep

One sweep SHALL stop after 64 rounds or 5 seconds. The bound SHALL apply to the new scan of `/proc` that proves the sweep. At the bound, or when a process stays, the launcher SHALL write a failure record, send the reason in the step end as `sweepFailure`, finish the phase as failed, and start no next step. The failure record SHALL name the bound that stopped the sweep.

#### Scenario: fork flood
- **WHEN** a step keeps forking during the sweep, so that a new process is present after each round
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

The launcher SHALL reap each zombie child with `wait4` before the new scan of `/proc`, and only when no step command and no helper runs. The new scan SHALL NOT count a zombie that the launcher reaped. It SHALL count a zombie whose parent is another process.

#### Scenario: reaped zombie not counted
- **WHEN** an orphan of the step is a zombie child of the launcher after the kill
- **THEN** the launcher reaps it, writes one record, and the new scan does not count it

#### Scenario: zombie of another parent
- **WHEN** the new scan lists a zombie whose parent is a live process other than the launcher
- **THEN** the scan counts it, and the sweep does not end

### Requirement: Sweep failure in the audit

The step end SHALL carry the reason of a failed sweep or a refused start in `sweepFailure`: `subreaper`, `survivor`, `cap-rounds`, `cap-time`, `proc` or `helper`. The server SHALL refuse an unknown value with 400. For an accepted step end with a reason, the server SHALL write the audit entry `runner.step.sweep-failed` with outcome failure before it answers. The stored entry SHALL hold the reason, the job and the step.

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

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
- **THEN** the launcher writes `the launcher could not set the child subreaper flag: <error>.`, writes a failure record with the reason `subreaper` to the step audit, finishes the phase as failed, and starts no step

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

In mode `pid1`, after each step ends, also after a timeout or a cancel, the launcher SHALL send `SIGKILL` to every other process of its PID namespace and reap it, and SHALL repeat until no other process is left. It SHALL then check with a walk of `/proc` that no other process is left.

#### Scenario: setsid escapee
- **WHEN** a step starts a child that calls `setsid()` and keeps running, and the step ends
- **THEN** the sweep ends the child before the next step starts, and the launcher writes one record with its process ID and its `comm` name

#### Scenario: double-fork daemon
- **WHEN** a step starts a daemon with a double fork, and the step ends
- **THEN** the sweep ends the daemon before the next step starts, and the launcher writes one record with its process ID and its `comm` name

#### Scenario: kill(-1) only as PID 1
- **WHEN** the sweep of mode `pid1` runs in a process whose process ID is not 1
- **THEN** the sweep sends no signal to process ID -1 and fails with the error `errNotPID1`

### Requirement: Subreaper sweep

In mode `subreaper`, after each step ends, the launcher SHALL send `SIGKILL` to each process whose parent is the launcher, reap it, and repeat until the launcher has no child. It SHALL NOT signal a process whose parent is another process.

#### Scenario: setsid escapee in subreaper mode
- **WHEN** the launcher is a subreaper and a step leaves a child that called `setsid()`
- **THEN** the sweep ends the child before the next step starts, with one record

#### Scenario: process of another parent
- **WHEN** a process in `/proc` has a parent other than the launcher
- **THEN** the subreaper sweep sends no signal to it

### Requirement: Bound of the sweep

One sweep SHALL stop after 64 rounds or 5 seconds. At the bound, or when a process stays, the launcher SHALL write a failure record, finish the phase as failed, and start no next step. The failure record SHALL name the bound that stopped the sweep.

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

### Requirement: End of the launcher as PID 1

When the launcher is process 1 of its PID namespace and ends, every other process of the namespace SHALL end.

#### Scenario: launcher crash as PID 1
- **WHEN** the launcher runs as process 1 of a PID namespace, a step leaves a `setsid()` child, and the launcher is killed with `SIGKILL` from outside the namespace
- **THEN** the child ends, and no process of the namespace is left

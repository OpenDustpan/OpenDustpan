# launcher-steps Specification

## Purpose
The launcher runs each step of a claimed phase with an argument list and no shell. It checks each step before it starts the program, refuses a bad step with the code launcher.step-invalid, and reports the exit of each step once. A claim that is lost or wrong stops the work. This spec does not define the steps that a unit sets or the rules that the server applies when it stores them.

## Requirements

### Requirement: StartStep no-shell start

When a launcher starts a checked step with StartStep, the launcher SHALL start the program with the argument list and no shell.

#### Scenario: StartStep without shell
- **WHEN** a checked step starts with StartStep
- **THEN** the launcher starts the program with the argument list and no shell.

### Requirement: StartStep bounds

When a step breaks the argument bounds, the launcher SHALL refuse the step with StartStep.

#### Scenario: refuse empty list
- **WHEN** a step has zero arguments
- **THEN** the launcher refuses the step with the NEW error code `launcher.step-invalid`.

#### Scenario: refuse too many or too large
- **WHEN** a step has more than 256 arguments or more than 131072 bytes in all or a NUL byte
- **THEN** the launcher refuses the step with the NEW error code `launcher.step-invalid`.

#### Scenario: refuse bad program
- **WHEN** a step program is neither a bare name nor a clean absolute path
- **THEN** the launcher refuses the step with the NEW error code `launcher.step-invalid`.

### Requirement: ReportExit once

When a step ends, the launcher SHALL report one exit code with ReportExit under its claim.

#### Scenario: ReportExit stores one code
- **WHEN** a step ends with ReportExit
- **THEN** the server stores one exit code for the step. (existing server behavior; this change adds no server work)

#### Scenario: ReportExit after restart
- **WHEN** the launcher restarts before it reports the exit
- **THEN** the launcher reads the local step state file and reports the stored exit once with no second start.

#### Scenario: restart during a running step keeps the log state
- **WHEN** the launcher restarts while a step runs, after the server acknowledged some chunks
- **THEN** the state file holds `NextLogSeq`, the chunk count and the running SHA-256 of the acknowledged chunks, and the report after the restart gives that count and that hash, not 0 and an empty hash.

#### Scenario: ReportExit wrong claim denied
- **WHEN** an exit report carries a handoff token from another claim
- **THEN** the server denies the report with code `claim-lost` and status 409. (existing server behavior; this change adds no server work)

#### Scenario: ReportExit signal kill mapped
- **WHEN** a step process ends by signal termination
- **THEN** the launcher reports exit code 128 plus the signal number: 143 for SIGTERM, 137 for SIGKILL.

### Requirement: stream ordered chunks

While a step runs, the launcher SHALL stream output as ordered chunks of at most 65536 bytes at a rate of at most 100 chunks per second per step.

#### Scenario: stream in order
- **WHEN** a step writes output
- **THEN** the server stores chunks in sequence order with no gap. (existing server behavior; this change adds no server work)

#### Scenario: resume from next sequence
- **WHEN** the log stream breaks mid-step
- **THEN** the launcher resumes from the stored next sequence number with no repeat.

#### Scenario: cut output at the chunk bound
- **WHEN** a step writes more than 65536 bytes at once
- **THEN** the launcher sends the output as chunks of at most 65536 bytes.

### Requirement: claim check at use

When the server gets a stream chunk or an exit report, the server SHALL check that the handoff token owns the claim. (existing server behavior; this change adds no server work)

#### Scenario: deny stream on lost claim
- **WHEN** a stream chunk carries a handoff token with no claim
- **THEN** the server denies the chunk with code `claim-lost` and status 409 (existing server behavior; this change adds no server work), and the launcher stops the step and reports no exit.

### Requirement: validate local file

When a runner operator runs the NEW command `opendustpan job steps validate` on a steps file, the command SHALL check the file locally with no server call. The file holds `name` and `args` for each step. The command SHALL accept a file only when the server accepts the name and the arguments of each step, and SHALL print the refusal text that the server gives for the same step.

#### Scenario: validate good file passes
- **WHEN** the file holds a valid steps list
- **THEN** the command prints the step count and exits 0.

#### Scenario: validate gives the server result
- **WHEN** a steps file with only `name` and `args` holds a hostile step, for example a duplicate name, a relative program or arguments above the byte bound
- **THEN** the command accepts or refuses it as `job.ValidateSteps` does for the same step with a role and a phase, and the refusal text is the same.

#### Scenario: validate bad file fails
- **WHEN** the file holds a bad bound or a bad program form or malformed JSON or a missing file
- **THEN** the command prints one machine-readable error per bad step with code `launcher.step-invalid` and exits 2.

### Requirement: Contain the step state files

The launcher SHALL keep each step state file inside the `steps` directory of its work directory and SHALL refuse a step name for which `job.ValidStepName` returns false.

#### Scenario: Hostile step ID is refused
- **WHEN** the step store gets a step name of `../x`, `a/b`, an absolute path, an empty string, `Foo` or `foo_bar`
- **THEN** the store refuses the name with an error and touches no file

#### Scenario: Root refuses an escape without the ID check
- **WHEN** a file name that leaves the `steps` directory reaches the store file function with the ID check bypassed
- **THEN** the `os.Root` of the `steps` directory refuses it and no file outside the directory changes

#### Scenario: a missing work directory stops the launcher
- **WHEN** the work directory that the flag `--work-dir` names does not exist
- **THEN** the launcher makes no directory, logs an error that names the directory and the flag `--work-dir`, returns the sandbox exit code and runs no step.

#### Scenario: Step directory failure stops the launcher
- **WHEN** the launcher cannot make or open the `steps` directory in its work directory
- **THEN** the launcher logs the error, returns the sandbox exit code and runs no step

#### Scenario: Startup refusals are log-only and run no step
- **WHEN** the work directory is a relative path or `/`, cannot be opened, or the launcher cannot make the `steps` directory
- **THEN** the launcher writes one log line that names the value and the flag `--work-dir`, returns the sandbox exit code, runs no step and writes no audit record

#### Scenario: State file I/O failure never sends a sequence twice
- **WHEN** the read or the store of the next log sequence fails, or the save of the step state after the exit report fails
- **THEN** the launcher stops the step, sends no chunk with an unconfirmed sequence, writes one log line and sends no log sequence number twice

### Requirement: The launcher prints its usage text

The launcher SHALL print each mode and each flag with its default on standard output, and stop with exit code 0, when its command line is `--help`, `-h`, `run --help`, `run -h`, `copy --help` or `copy -h`. It SHALL NOT print the usage text when it starts under the name of a helper.

#### Scenario: An operator asks for help
- **WHEN** Operator runs `dustpan-launcher --help` with no server and no handoff.
- **THEN** The launcher prints the flags `--work-dir` and `--secrets-dir` with their defaults and stops with exit code 0.

#### Scenario: A helper gets the flag
- **WHEN** A tool starts the launcher under the name `git-credential-dustpan` with the argument `--help`.
- **THEN** The launcher runs as the helper and prints no usage text.

### Requirement: The stop test stops a running step

The test that proves the stop of a running step SHALL send the stop signal only after the process of the step runs, and SHALL NOT use a wall-clock timer to choose that moment.

#### Scenario: Stop of a running step
- **WHEN** the launcher gets the stop signal while the process of a step runs
- **THEN** the step ends with the exit code of SIGINT and the launcher reports the stop message

#### Scenario: Slow start of the launcher
- **WHEN** the launcher needs a long time to reach the process start of the step
- **THEN** the test sends no stop before the process runs, and the test result does not change

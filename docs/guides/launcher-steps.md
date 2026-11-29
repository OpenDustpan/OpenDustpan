# Check the steps of a launcher job

The launcher starts each step of a job as an argument list. It starts no shell.
Text such as `a; rm -rf x` stays one argument of the program. The launcher
checks each step before it starts the process. `opendustpan job steps validate`
runs the same check on a local file, and it makes no call to a server.

## The rules of a step

| Rule | Limit |
| --- | --- |
| Number of arguments | 1 to 256 |
| Size of all arguments together | 131072 bytes at most |
| NUL byte in an argument | Not allowed |
| Program (the first argument) | A bare name such as `sh`, or a clean absolute path such as `/usr/bin/sh` |

A relative path such as `./run` or `bin/run` is not a bare name. A path such as
`/usr/../usr/bin/sh` is not clean. A step that breaks a rule does not start.
The launcher writes the refusal to the job log, ends the phase failed, and
writes a "step refused" record to the launcher log with the claim, the step
and the reason. The launcher has no audit sink. The error code is
`launcher.step-invalid`.

## Check a steps file

Write the steps in a JSON file:

```json
{"steps": [{"name": "say", "args": ["echo", "hello; world"]}]}
```

Check the file:

```sh
opendustpan job steps validate steps.json
```

A good file prints one line and the command exits with 0:

```text
1 step is valid
```

A bad file prints one JSON line for each refused step on the standard output,
and the command exits with 2:

```json
{"step":"bad","code":"launcher.step-invalid","message":"the program of the step is not a bare name or an absolute path"}
```

## Restart of the launcher

The launcher keeps one state file for each step in the directory `steps` of its
work directory, as `steps/<job>.<phase>/<step>.json`. The work directory
(`--work-dir`, default `/dustpan/work`) must exist and be an absolute path
before the launcher starts. The launcher makes only the directory `steps` in
it. If the work directory does not exist, or `steps` is a file, the launcher
writes "prepare the step state directory" to its log, runs no step and exits
with the exit code 67. Make the work directory in the image or the volume of
the launcher. A state file of another
job or phase is never used. The state is `starting`, `running` or `done`. After
a restart the launcher reads the file. It starts no step a second time. A step
that was `done` and not reported gets its stored exit code reported once. A step
that was `starting` or `running` ends with the exit code -1, and the phase
fails. If the state holds the process ID of the step, the launcher first stops
the process group of the step with SIGKILL, one time. Before it sends the
signal, it compares the boot ID of the host and the start time of the process
with the values in the state file. If the host restarted, the process ID now
belongs to another process, or the state has no start identity, the launcher
stops no process and writes "no process of the step was ended after the
restart" to its log. If the first process of the step ended but other
processes of its group still run, the launcher sends SIGKILL to each of these
processes that started after the first process, one at a time. Just before
each signal, it reads the start time of the process again, and it does not
signal a process whose start time changed. The start identity comes from `/proc`. On a host with no
`/proc`, such as macOS, the launcher stores no start identity and stops no
process after a restart.

If a state file is not valid, the launcher does not start the step, and the
phase fails. For an unknown state, the launcher log has a `step refused` record
with the claim, the step and the reason. For a state file that the launcher
cannot read or parse, for example a file that is not JSON, the launcher writes
one line "read the step state" to its log and no `step refused` record.

## Log stream

The launcher sends the output of a step in chunks of at most 65536 bytes, and
at most 100 chunks in one second for each step.

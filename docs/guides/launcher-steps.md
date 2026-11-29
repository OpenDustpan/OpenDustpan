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

### Refusal texts

Each refusal has the code `launcher.step-invalid`. The message is one of these
texts. A refused step gives the exit code 2.

| Message | Cause |
| --- | --- |
| `the step name is not valid` | The step name is not valid. |
| `the step has no program` | The argument list is empty, or the first argument is empty. |
| `the step has N arguments, above 256` | The step has more than 256 arguments. N is the number. |
| `an argument of the step holds a NUL byte` | An argument holds a NUL byte. |
| `the arguments of the step hold more than 131072 bytes` | The arguments together are larger than 131072 bytes. |
| `the program of the step is not a clean absolute path` | The program is an absolute path that is not clean. |
| `the program of the step is not a bare name or an absolute path` | The program is a relative path, such as `./run`. |

The command also refuses the file as a whole, with an empty `step` field and
the exit code 2:

| Message | Cause |
| --- | --- |
| `the steps file cannot be read` | The directory of the file cannot be opened, or the file cannot be opened. |
| `the steps file cannot be read or closed` | The file cannot be opened, and the close of its directory also failed. |
| `the steps file cannot be read or is too large` | The file opened, and then a read or a close failed, or the file is larger than 4194304 bytes. A directory gives this text. |
| `the steps file is not valid JSON` | The file is not JSON of the form above, or a JSON list of steps. |
| `the steps file has no steps` | The file has no step. |

A file with more than one valid step prints `N steps are valid`, where N is
the number of steps. The exit code is 0.

If you give no file argument, or more than one, the command writes this text
to the standard error and exits with 1:

```text
opendustpan: job steps validate needs the path of a steps file: run opendustpan job steps validate <file>
```

## Put the steps on a unit

The server stores the steps of a unit in the settings of the unit. Send the
request with the method PUT to this route:

```text
/api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/settings
```

The field `steps` of the request body is a list of step objects. Each step has
these fields: `name`, `role` (`hook` or `tool`), `phase` (`plan` or `apply`),
`args` (a list of text), `env`, `dir`, `timeoutSeconds`, `allowFailure` and
`outputs`. The body has no field for `changesResources`: the server sets it. A
field that the body type does not have fails the request.

A step in the settings needs `role` and `phase`. The file of the command
`opendustpan job steps validate` has neither. Add them to each step:

```sh
curl -X PUT \
  -H "Authorization: Bearer $TOKEN" \
  -H "If-Match: \"0\"" \
  -H "Content-Type: application/json" \
  -d '{"steps": [{"name": "say", "role": "tool", "phase": "plan", "args": ["echo", "hello; world"]}]}' \
  "https://dustpan.example.com/api/dustpan/v1/namespaces/NAMESPACE/units/UNIT_ID/settings"
```

Replace `$TOKEN`, `dustpan.example.com`, `NAMESPACE` and `UNIT_ID` with your
values. The header `If-Match` holds, in quotes, the version of the settings that
you read. Use `"0"` for a unit that has no settings record. A request with no
`If-Match` header gets 428. A version that is not current gets 412.

The call needs the actions `unit:manage` and `unit:define-steps` on the unit. A
caller that lacks an action gets 403.

On success, the server answers 200. The body holds `unitID`, `namespace`,
`version`, `updatedAt`, `settings` and `effective`, and the header `ETag` holds
the new version. The field `settings.steps` is the stored list. The field
`effective.steps` holds the `value` and its `origin`.

A step that breaks a rule gets 400 with the error code
`unit-settings.invalid`. The message names the first step that fails. For
example, for a step with the program `./run`:

```text
unit settings: unit settings are not valid: step 0 "say": job request is not valid: program "./run" must be a bare name or a clean absolute path
```

A `timeoutSeconds` that is below 0 or above 86400 also gets 400 with the code
`unit-settings.invalid`. The message is `unit settings are not valid: step N:
the timeout is 0 to 86400 seconds`, where N is the number of the step, from 0.

The server and `opendustpan job steps validate` use the same rule for the name
of a step. The other rules of the server for the program and the arguments are
in the same form as the rules of the command, but the code has them in two
places, and their texts are different.

## Who starts the launcher

A runner starts the launcher for each claimed phase. In this role, the runner is
the coordinator. This version ships no runner that starts the launcher. You
cannot start a launcher by hand for a real job. The command line of the launcher
holds the mode `run`, `--server`, `--handoff` and, when the value is not the
default, `--work-dir`. The default work directory is `/dustpan/work`. The
command line has no phase flag. For the handoff `pipe`, which the isolation
`process` uses, the coordinator writes the handoff token to a pipe that the
launcher inherits as file descriptor 3.

These words have a fixed meaning:

- Claimed phase: a phase is the work that one executor does with one claim. A
  claimed phase is a phase that a runner has claimed.
- Handoff: the delivery of a handoff token from the runner to its launcher. The
  flag `--handoff` names the form: `kubernetes`, `stdin`, `vsock` or `pipe`.
- Coordinator: the role of a runner. It claims work and starts one launcher for
  each claim. It never runs a step itself.

The code gives an operator no step that starts the launcher by hand. The
operator sees these things:

- The launcher log on its standard error, with the lines that this guide names.
- The state file of each step in `<work-dir>/steps/`.

## Host requirement

At start, the launcher sets `PR_SET_NO_NEW_PRIVS` on each thread. Each step
inherits it. If the kernel or the sandbox refuses the call, for example with
"operation not supported", the launcher writes "protect the launcher process"
to its log and exits with the code 67. It runs no step. The launcher makes this call before it reads its command line,
so on such a host it prints this error before anything else, also for
`--help`. Run the runner on a
host and in a sandbox that allow the call.

## Restart of the launcher

This section tells what the launcher does when it finds a state file that an
earlier start left. The operator sees the result in the launcher log and in
the state files. The operator does not start the launcher.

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

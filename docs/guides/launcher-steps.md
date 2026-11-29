# Check the steps of a launcher job

The launcher starts each step of a job as an argument list. It starts no shell.
Text such as `a; rm -rf x` stays one argument of the program. The launcher
checks each step before it starts the process. The server runs the same rules
when you save the steps of a unit and when it makes a job. The command
`opendustpan job steps validate` runs the rules of the server on a local file,
and it makes no call to a server.

## The rules of a step

| Rule | Limit |
| --- | --- |
| Name of a step | 1 to 63 lowercase letters, digits and `-`, with a letter or a digit at each end |
| Names of all steps | Each name is unique |
| Number of steps | 1 to 64 |
| Number of arguments | 1 to 256 |
| Size of the arguments of all steps together | 131072 bytes at most |
| NUL byte in an argument | Not allowed |
| Program (the first argument) | A bare name such as `sh`, or a clean absolute path such as `/usr/bin/sh` |

A relative path such as `./run` or `bin/run` is not a bare name. A path such as
`/usr/../usr/bin/sh` is not clean. A step that breaks a rule does not start.
The launcher writes the refusal to the job log, ends the phase failed, and
writes a "step refused" record to the launcher log with the claim, the step
and the reason. The launcher has no audit sink. The error code is
`launcher.step-invalid`.

## Check a steps file

Write the steps in a JSON file. The file holds `name` and `args` for each step
only. The command does not check `role` and `phase`: the settings body of the
server adds them (see "Put the steps on a unit").

```json
{"steps": [{"name": "say", "args": ["echo", "hello; world"]}]}
```

The command also accepts a bare JSON list of steps, with no `steps` key:

```json
[{"name": "say", "args": ["echo", "hello; world"]}]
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
{"step":"bad","code":"launcher.step-invalid","message":"step 0 \"bad\": job request is not valid: program \"./run\" must be a bare name or a clean absolute path"}
```

### Refusal texts

Each refusal has the code `launcher.step-invalid`. A refused step gives the
exit code 2. The message of a rule of one step is `step I "NAME": ` followed by
one of these texts. I is the number of the step in the file, from 0. These are
the texts that the server gives for the same step.

| Text | Cause |
| --- | --- |
| `job request is not valid: name must be 1 to 63 lowercase letters, digits and '-'` | The step name breaks the name rule. |
| `job request is not valid: a step needs 1 to 256 arguments, got N` | The argument list is empty, or has more than 256 arguments. N is the number. |
| `job request is not valid: an argument holds a NUL byte` | An argument holds a NUL byte. |
| `job request is not valid: program "P" must be a bare name or a clean absolute path` | The program is empty, a relative path such as `./run`, or an absolute path that is not clean. P is the program. |

A rule across steps gives a message with no `step I "NAME": ` start, and an
empty `step` field. The command checks these rules, the limit of 64 steps, the
limit of 131072 bytes and the rule of unique names, only after each step passes
its own rules. A file with a bad step and a duplicate name shows the bad step
first:

| Text | Cause |
| --- | --- |
| `job request is not valid: a runner job needs 1 to 64 steps, got N` | The file has more than 64 steps. N is the number. |
| `job request is not valid: step I: name "NAME" is not unique` | Two steps have the same name. I is the number of the second step. |
| `job request is not valid: the arguments of all steps have N bytes, above 131072` | The arguments of all steps together are larger than 131072 bytes. |

The command also refuses the file as a whole, with an empty `step` field and
the exit code 2:

| Message | Cause |
| --- | --- |
| `the steps file cannot be read` | The directory of the file cannot be opened, or the file cannot be opened. |
| `the steps file cannot be read or closed` | The file cannot be opened, and the close of its directory also failed. |
| `the steps file cannot be read or is too large` | The file opened, and then a read or a close failed, or the file is larger than 4194304 bytes. A directory gives this text. |
| `the steps file is not valid JSON` | The file is neither a JSON object with a `steps` list nor a bare JSON list of steps. |
| `the steps file has no steps` | The file has no step. |

A file with more than one valid step prints `N steps are valid`, where N is
the number of steps. The exit code is 0.

If you give no file argument, or more than one, the command writes this text
to the standard error and exits with 1:

```text
opendustpan: job steps validate needs the path of a steps file: run opendustpan job steps validate <file>
```

## Before you start

You need a server, a token, a namespace and a unit with its ID. A tool CLI
makes the unit against the server: `pulumi stack init` makes a Pulumi stack,
and `tofu init` makes an OpenTofu workspace. The
[quickstart](quickstart.md) shows both commands. The
[dev server guide](dev-server.md) shows them for a local server.

To start a local server for a trial, run:

```sh
opendustpan dev --ephemeral --listen 127.0.0.1:8080
```

The server listens on `http://127.0.0.1:8080` with plain HTTP. Use another
port in `--listen` if port 8080 is in use. The command makes the namespace
`dev`. The data directory is temporary, and a clean stop deletes it. The
banner names it in the line `Data`. It prints the path of the token file in
the line `Token`, and the line `Settings` names the file `dev.env`. The command
made that file in the data directory. Load it in your shell. It sets `DUSTPAN_ADMIN_TOKEN` to the
administrator token and `DUSTPAN_SERVER` to the address of the server:

```sh
. <data directory>/dev.env
TOKEN="$DUSTPAN_ADMIN_TOKEN"
```

Then make a unit with the command of its tool. For example, for a Pulumi stack
in the namespace `dev`:

```sh
pulumi login
pulumi stack init dev/demo/dev
```

For a server that is not a local `dev` server, use the namespace, the server
address and an access token that you have. The [access tokens
guide](access-tokens.md) shows how to make a token. Send it in the header
`Authorization: Bearer <token>`.

To list the units of a namespace with their IDs, send this request:

```sh
curl -H "Authorization: Bearer $TOKEN" \
  "http://127.0.0.1:8080/api/dustpan/v1/namespaces/dev/units"
```

The answer is `{"units": [...]}`. The field `unitID` of each entry holds the
ID of the unit. The fields `tool`, `reference` and `name` tell which unit it
is. A rename keeps the ID. The [inventory API
reference](../reference/inventory-api.md) lists the other fields. In the next
section, `NAMESPACE` is the namespace of the unit (`dev` here), and `UNIT_ID`
is the field `unitID`.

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
  "http://127.0.0.1:8080/api/dustpan/v1/namespaces/NAMESPACE/units/UNIT_ID/settings"
```

This example uses the local server from "Before you start". Set `$TOKEN` as
shown there, and replace `NAMESPACE` and `UNIT_ID` with your values. For a
remote server, replace `http://127.0.0.1:8080` with its address, for example
`https://dustpan.example.com`, and use a token for that server. The header `If-Match` holds, in quotes, the version of the settings that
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

The server and `opendustpan job steps validate` call the same functions for the
name, the arguments and the rules across steps. A file that the command accepts
has a name and arguments that the server accepts, and the texts are the same.
The command does not check `role`, `phase`, `env`, `dir` or `outputs`.

## Who starts the launcher

A coordinator starts the launcher for each claimed phase. The coordinator is
the role of a runner: it claims work, starts one launcher for each claim, and
never runs a step itself. This version ships no runner that starts the
launcher. You cannot start a launcher by hand for a real job. The command line of the launcher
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
- Coordinator: see the start of this section.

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
`--help`. A host or a sandbox that refuses the call cannot run the launcher.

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

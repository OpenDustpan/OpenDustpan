# Run the steps of a phase as a separate user

By default, the steps of a phase run as the user of the launcher. A launcher
that has a step user runs each step as that user, with its own group. A step
then cannot read or change the files of the launcher, and it cannot signal the
launcher.

To set `$SERVER` and `$TOKEN` for the job request, see
[Start a local server for these guides](local-server.md).

The coordinator of a sandbox sets the step user. Only a Firecracker or a
gVisor coordinator can set it. The setting is part of the runner binary, not of
the server. A runner that has no such setting runs the steps as the user of the
launcher. The Kubernetes coordinator and the `process` sandbox set no step user.

## Set the step user

The launcher reads the step user from two flags of `run`:

```text
dustpan-launcher run --server https://dustpan.example.com --handoff stdin \
  --step-uid 3000 --step-gid 3000
```

Each flag takes decimal digits with no sign and no leading zero, at most
4294967294. Give both flags or none.

The launcher ends before the first step, with exit code 64 (`ExitUsage`), when:

- the user is 0 or the group is 0,
- the user is the user of the launcher, or the group is the group of the
  launcher,
- only one of the two flags is set.

## What the launcher needs

The launcher must start with exactly two capabilities, `CAP_SETUID` and
`CAP_SETGID`. The ambient set must be empty, and `no_new_privs` must be set.
The launcher ends with exit code 67 (`ExitSandbox`) before the session
exchange when the sets are different. The message names the set and the bit.

A launcher with no step user must have no capability at all. When it has one, it
empties its permitted, effective, inheritable and ambient sets at its start. Then
it starts its own binary again in the same process, with the same process ID and
the same arguments, because the kernel keeps the sets for each thread. Its log has
the line `the launcher has no step user: start it again with no capability`. The
second start has the variable `DUSTPAN_LAUNCHER_RESTARTED`. The launcher then reads
the sets of each thread, and it ends with exit code 67 when a capability is left.
It does not check the bounding set. The user of the launcher must be able to
execute the binary.

This applies also to a launcher that runs as user 0. Its steps run as user 0 with
no capability, so they lose the defaults of the container, `CAP_DAC_OVERRIDE`
included. Such a step cannot read or write a file that the mode of the file
refuses to user 0, and it cannot change an owner or install a system package. The
launcher loses the same rights. The checkout, the plugin cache and the memory
volume work when user 0 owns them. This is what occurs when another user owns
them:

| What another user owns | What occurs | Example of the message |
| --- | --- | --- |
| The work directory | The launcher ends with exit code 67. No step starts. | `make the steps directory in "<directory>": mkdirat steps: permission denied` |
| The directory `checkout` in the work directory | The launcher ends with exit code 67. No step starts. | `set the mode of checkout: chmod <directory>: operation not permitted` |
| The memory volume directory (`--secrets-dir`) | The launcher ends with exit code 67. No step starts. | `permission denied` |
| A source file with mode 0600 | The step fails. The launcher reports the failed phase and ends with exit code 0. | OpenTofu: `The file "main.tf" could not be read.` The Pulumi CLI: `permission denied` |
| The plugin cache (`TF_PLUGIN_CACHE_DIR` or `PULUMI_HOME`) with mode 0755 | The step that installs a plugin fails. The launcher reports the failed phase and ends with exit code 0. | OpenTofu: `Failed to install provider`. The Pulumi CLI: `creating plugin root: mkdir <directory>: permission denied` |

Give the files to the user of the launcher, or put the package in the image. The
launcher sets neither `TF_PLUGIN_CACHE_DIR` nor `PULUMI_HOME`. Without them, each
tool writes its plugins in the checkout or in the home directory of the step, and
the launcher makes both.

Some versions of the Pulumi CLI do not include the language plugin for YAML, for
example 3.282.0. Such a CLI downloads the plugin at the first use. When the runner
has no internet access, install the plugin in the image with
`pulumi plugin install language yaml <version>`. Set `PULUMI_HOME` in the step to
the directory that holds it.

The launcher reads the lines `CapPrm`, `CapEff`, `CapAmb` and `NoNewPrivs` of
`/proc/self/status`. When a line is missing, the launcher ends with exit code 67.
The message names the line, for example:

```text
the capability sets cannot be read: the line CapAmb is missing. In a gVisor sandbox, the gVisor version may be too old
```

In the gVisor source, old versions do not write `CapAmb` and `NoNewPrivs`. For
example, the release `20260504.0` does not write them. This statement comes from
reading the gVisor source. Nobody ran the launcher on an old gVisor or on a
current gVisor. To check a sandbox, run this command in it. It must print four
lines:

```sh
grep -E '^(CapPrm|CapEff|CapAmb|NoNewPrivs):' /proc/self/status
```

The launcher binary must be built with `CGO_ENABLED=0`, because the launcher sets
`no_new_privs` on every thread, and a binary with cgo cannot do that. Another
binary ends with exit code 67.

The step user must be able to search and write the work directory. The memory
volume directory (`--secrets-dir`) must have mode 0711, and the launcher user
or user 0 must own it. The directory name has at most 55 bytes, so that the path
of the helper socket fits the 107 bytes of `sun_path`. A longer name ends the
launcher with exit code 64.

## What the launcher does

The launcher cannot create, remove or signal anything that the step user owns,
because it has no capability for it. It starts a short-lived child of itself,
`dustpan-step-child`, for each such action. The child runs as the step user with
an empty environment, does one action and ends. It ends after five seconds at
most, and the launcher waits as long. Only the checkout has more time: at most
10 minutes, with the download of the code.

| Action | What the child does |
| --- | --- |
| Make a directory | Makes the checkout, the home, the temporary directory and the directory of each step with mode 0700. It refuses a directory that exists. |
| Remove | Removes the directory of a step with what it holds. |
| Read | Checks the working directory `dir` of a step in the checkout. |
| Write | Writes one credential file or CLI configuration file, at most 64 KiB, with mode 0600. It never replaces a file and never follows a link. |
| Check | Checks the type, the owner and the mode of a directory or a file that an earlier child made. |
| Open and create | Opens or makes the plan file in the checkout and gives it to the launcher. It refuses a link out of the checkout and a checkout that is a link. |
| Link | Links the OpenTofu credentials helper and the Pulumi plugin directory. |
| Bind | Binds the helper socket with mode 0600 and gives it to the launcher. |
| Checkout | Checks the git pack of the code of the job and writes its files to the empty checkout. It gets the pack as an open file that it can only read. |
| Signal | Sends `SIGINT` or `SIGKILL` to the process group of a step. |

The steps of one phase share the step user. The mode 0700 of the directory of a
step does not separate two steps of one phase. A process that an earlier step
leaves running can read the directory of a later step.

## Read what ran

The step end holds `runAs`, the user and the group of the step. The job API
shows it on each step as `runAs`. The value is `null` for a step that has no
record of it.

The server writes one audit entry, `runner.phase.step-user`, for each phase that
has a step user. It holds the user and the group. A step user that the server
refuses writes `runner.session.refused` with one fixed reason, for example
`step-user-range`. The proxy exchange refuses each step user with the reason
`step-user-proxy`.

## The step user of a machine runner

The coordinator of a machine runner sets the step user for each claim. Only the
isolation `firecracker` and `gvisor` take a step user. The user and the group
are each from 1 to 4294967294. The coordinator writes the same user and group
in the sandbox spec and in the command line of the launcher, and it checks both
again before it starts the sandbox. The launcher rule for the capabilities is
in [What the launcher needs](#what-the-launcher-needs).

No test of this project runs the launcher in a gVisor sandbox yet. Before you use
a step user there, read the capability lines in your image with the `grep`
command of the table below.

The coordinator refuses a claim before it opens a proxy session or starts a
sandbox, and it gives the claim back to the server. The job log gets one blocked
line with the reason `start-failed`. The server writes one audit entry with the
action `runner:claim`, the outcome `denied` and the change `event` with the value
`claim-refused`.

| Refusal | What the coordinator says | The command that helps |
| --- | --- | --- |
| A step user on the isolation `kubernetes` or `process`. | `a step user is for the isolation firecracker or gvisor only, not <isolation>` | `opendustpan runner pools list --namespace <namespace>` |
| A user 0, a group 0, or only one of the two. | `the step user must have a user and a group, and neither can be 0` | `id <user>` in the image |
| A user or a group above 4294967294. | `the step user must have a user and a group of at most 4294967294` | `id <user>` in the image |
| The command line and the spec name different step users. | `the command line names the step user <uid>:<gid>, and the spec names <uid>:<gid>` | The `curl` command below |
| The launcher ends with exit code 64, 65, 66 or 67. | The coordinator gives the claim back with the reason `launcher-exit` and the exit code. | `grep -E '^(Cap\|NoNewPrivs)' /proc/self/status` in the image |

A release that fails leaves the claim to its lease. The coordinator
logs one line and returns an error, so that the runner can stop its renewal of
that claim. The claim ends when the lease expires, and the next poll takes the
operation over.

The server counts each release with the reason `step-user-refused` or
`launcher-exit` for a phase. The third one fails the phase. The reason of the job
starts with `the runner refused this phase 3 times.` and names the last refusal.
Read the job to see the reason and the
`runAs` of each step:

```sh
printf 'Authorization: Bearer %s\n' "$TOKEN" | curl -H @- \
  "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"
```

Read the refusals in the audit log:

```sh
printf 'Authorization: token %s\n' "$DUSTPAN_ADMIN_TOKEN" | curl -H @- \
  "$SERVER/api/audit/entries?organization=acme&pageSize=50"
```

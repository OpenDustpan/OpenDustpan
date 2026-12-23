# Launcher

`dustpan-launcher` is the program that runs one claimed phase of a job. A
runner starts it in a sandbox or in a Kubernetes Job, and gives it a handoff
token. The launcher opens a job session on the server with that token, runs
each step of the phase, sends the log of each step to the server, and
finishes the phase.

The launcher is one static binary with no cgo. It runs steps on Linux only.
It also builds on macOS, where the mode `run` stops with the exit code 67. It
needs nothing from the image of the steps: no shell, no git and no C library.

Build it with `make build-launcher`. The binary is `bin/dustpan-launcher`.

## Modes

| Command line | What it does |
| --- | --- |
| `dustpan-launcher run --server <URL> --handoff <handoff>` | Runs one claimed phase. |
| `dustpan-launcher --help` or `dustpan-launcher -h` | Prints each mode and each flag with its default, and stops with exit code 0. `run --help` and `copy --help` print the same text. It needs no server and no handoff. |
| `dustpan-launcher copy --dest <directory>` | Copies the binary to the directory as `dustpan-launcher` with mode 0711, and stops. The owner reads, writes and runs the copy. Every other user only runs it. The init container of a Kubernetes Job uses it. |
| `dustpan-launcher proxy --listen <address>` or `dustpan-launcher proxy --listen-socket <path>` | Runs the job proxy of one claim outside the sandbox. It takes exactly one of the two flags. It refuses to run as root. Put the socket in a directory that only the user of the job proxy can enter. If the mode stops without a cleanup, delete the socket file before the next start on that path. |
| `dustpan-launcher forward --listen <address> --socket <path>` | Runs the forwarder of a sandbox that has no network. It carries each connection from a loopback address to the Unix socket of the job proxy. |
| `terraform-credentials-dustpan get <host>` | The credentials helper of OpenTofu. |
| `git-credential-dustpan get` | The git credential helper of the git credential mode `forge`. |
| `dustpan-sweep-helper pid1` or `dustpan-sweep-helper subreaper` | The sweep helper of a separate step user. The launcher starts it from `/proc/self/exe` as the step user. The binary refuses each other argument list. Do not start it by hand. |

The two helpers are links to the launcher binary. The launcher selects the
helper from the name of the link. A helper asks the launcher of the step for
a token over the Unix socket that `DUSTPAN_HELPER_SOCKET` names. The helper
of OpenTofu writes `{"token": "..."}` for the host of the server and `{}` for
other hosts. The git helper writes a token only for `https`. The helpers
refuse `store` and `forget` of OpenTofu, and ignore `store` and `erase` of
git.

## Flags of the mode run

| Flag | Value |
| --- | --- |
| `--server` | The URL of the server, with `https`, and with no user, query or fragment. Use the public URL of the server: the session exchange signs it. |
| `--allow-tls12` | `true` or `false`. The default is `false`. With `true`, allow TLS 1.2 for all connections. |
| `--tls12-destinations` | Exact `host:port` keys, separated by commas. The default is an empty list. Use port 443 for a server URL with no port. |
| `--handoff` | How the launcher gets the handoff token: `pipe`, `stdin`, `kubernetes` or `vsock`. |
| `--work-dir` | The directory of the checkout, the home directory and the temporary directory of the steps. The default is `/dustpan/work`. The directory must exist before the launcher starts, and the launcher does not create it. A missing directory stops the launcher with the sandbox exit code 67 and an error that names the directory and `--work-dir`. |
| `--secrets-dir` | The memory-backed volume of the credential files. The default is `/dustpan/secrets`. It must be on `tmpfs` or `ramfs`. |
| `--coordinator`, `--ca-file`, `--token-file` | For the handoff `kubernetes` only. |

For the rules of the keys, see [TLS versions](tls.md). The launcher uses
its own flags. It does not read the settings of the server.
The separate `proxy` process takes the same two TLS flags with its listener.
Give the proxy its own flags for connections to package registries.
A flag on the `run` process does not change a separate process.

No flag and no environment variable carries a credential. The launcher
reads the proxy variables `HTTPS_PROXY` and `NO_PROXY` of its own
environment for its calls to the server. A step never gets them from the
launcher. A key of `--tls12-destinations` for the server does not change the
TLS connection to an `https://` proxy: that connection uses TLS 1.3, unless
`--allow-tls12` is set or a key names the `host:port` of the proxy. An unknown flag, a
flag twice or a flag with no value stops the launcher with the exit code 64.

The handoff `pipe` reads the token from file descriptor 3. The handoff `stdin`
reads it from the standard input. Each one must be a pipe: the launcher
refuses a regular file, a terminal and a socket. The launcher reads the token
once, closes the pipe, and never writes the token to its output or to a log.

## What the mode run does

1. It sets `PR_SET_DUMPABLE` to 0, and `PR_SET_NO_NEW_PRIVS` to 1 on each
   thread. A process of a step cannot read the memory of the launcher, and a
   step cannot get more privileges through a set-user-ID program. It sets
   close-on-exec on each descriptor that it got from the runner, except the
   handoff pipe until it reads it. A step gets only its standard input,
   output and error.

   With no step user, it must have no capability. When it has one, it empties
   its capability sets and starts its own binary again in the same process. The
   second start has the variable `DUSTPAN_LAUNCHER_RESTARTED`. A second start
   that still has a capability stops with the exit code 67.

   It reads its capability sets from `/proc/self/status`. When a line is missing,
   for example `CapAmb`, it stops with the exit code 67, and the message names
   the line. An old gVisor may be the reason. This statement comes from reading
   the gVisor source. Nobody ran the launcher on an old gVisor or on a current
   gVisor. See
   [What the launcher needs](../guides/runner-step-user.md#what-the-launcher-needs).
2. It checks that the secrets directory is on `tmpfs` or `ramfs`, and creates
   in it a directory with mode 0700. It deletes that directory at the end.
3. It reads the handoff token and exchanges it at `POST /runner/v1/session`
   for a job session. The launcher makes the Ed25519 key of the session in
   memory, and signs each later call with it. The launcher sends its release
   in the header `Dustpan-Release`. When the server answers
   `version-ahead`, the launcher tries again every 10 seconds for at most
   15 minutes.
4. It renews the claim at a third of the lease, at
   `POST /runner/v1/session/renew`.
5. For each step, in order, it:
   1. records the start of the step.
   2. starts the argument list of the step with no shell, in its own session
      and process group, with the standard input on `/dev/null`, and the standard output
      and the standard error on one pipe.
   3. sends the output as log chunks of at most 256 KiB, at least every
      2 seconds, to `PUT /runner/v1/session/steps/{step}/logs/{seq}`, after
      the masks.
   4. ends the process group of the step, also the processes that the step
      left running in that group. A process that makes its own session or
      process group with `setsid` or `setpgid` leaves the group, and this
      release does not end it.
   5. records the end of the step with its exit code, the number of chunks
      and the SHA-256 of the log.
6. It finishes the phase at `POST /runner/v1/session/finish`. The phase
   succeeds when each step ends with the exit code 0, or with another code
   on a step that allows a failure. The first step that fails stops the
   phase, and the finish names the step.

### The code of a job

When the assignment names a commit, the launcher gets the code before the first
step. When it names none, the steps run in an empty checkout directory, and
the log of the launcher says so. A phase
that changes resources never runs with no code: the launcher ends it with the
exit code 68.

1. The launcher asks for the code at `GET /runner/v1/session/source`. While the
   server still gets it from the Git host, the launcher asks again after the
   time of `Retry-After`. The launcher has at most 10 minutes for this download
   and the checkout together. When the time ends, the reason of the phase says
   how much of it each part used.
2. It writes the git pack to a file on the disk of the work directory. The file
   has no name, so no step can open it.
3. It compares the commit, the size and the SHA-256 of the pack with the
   assignment and with the headers of the answer.
4. It computes the ID of each object from its content, and checks each path,
   mode and symbolic link that the commit reaches. Then it writes the files to
   the checkout, with no `.git` directory. With a
   step user, a child of the launcher does it as that user.
5. It opens the directory of the code location in the checkout. The steps start
   there. The directory of a step is relative to it. A directory that the commit
   does not have, a file, a submodule, or a link that leads out of the checkout ends the phase
   before the first step, with the exit code 68. A link to another directory of the
   checkout is allowed. The steps then run in the directory to which it points.

The launcher renews its claim during this work. A cancel, a lost claim or a stop
of the launcher ends it. After any error, no step starts, and the reason of the
phase starts with `source:`. The launcher then deletes the files that it wrote.
With a step user it has five seconds for this, so many files can stay. It also
keeps the directory when the child does not end. The log says that the directory
stays. The launcher does not delete a file that was in the checkout before.

| Limit | Value |
| --- | --- |
| The git pack | 2 GiB |
| The objects of the pack after decompression, together | 8 GiB |
| The files of the checkout, together | 8 GiB |
| The files, links and directories of the checkout | 500,000 |
| An object that takes part in a delta | 512 MiB |

The work directory needs space for the pack, for the objects that the pack
stores as deltas, and for the files. The process that writes the checkout holds
one object of a delta in memory, with the delta itself. So a repository with
large files that change often needs more memory than a small one.

### After a launcher restart

The launcher keeps the state of each step in its work directory. When it
restarts while a step ran, it ends the process group of that step only while
the leader of the step still runs. When the leader has ended, the launcher
sends no signal, because a new process can have the number of the group. It
writes an audit record and a log line that name the step and the number of
processes that may still run. This launcher release runs no sweep, so end
those processes on the host. A step that was still starting is
refused, and the launcher does not start it again.

### The program and the environment of a step

The first argument of a step is a clean absolute path, or a bare name that
the launcher finds in the absolute directories of its own `PATH`. The
launcher refuses a relative path and an argument with a NUL byte. The
directory of a step must be inside the checkout, also through a link.

A step never gets the environment of the launcher. It gets `PATH`, `HOME`,
`TMPDIR`, `LANG=C.UTF-8`, the variables of the launcher, and its own
variables. The variables of the launcher are `DUSTPAN_JOB_ID`,
`DUSTPAN_PHASE`, `DUSTPAN_STEP`, `DUSTPAN_UNIT`, `DUSTPAN_NAMESPACE` and
`DUSTPAN_SERVER_URL`. A step variable that sets `PATH`, `HOME`, `TMPDIR` or
`LANG`, that starts with `DUSTPAN_`, or that names a credential, fails the
step before its program starts.

A step of the role `tool` of an OpenTofu job also gets `TF_CLI_CONFIG_FILE`.
It names the file `tofu.tfrc` in the directory of the step. The file names the
credentials helper `dustpan` and holds no token. The launcher links itself as
`.terraform.d/plugins/terraform-credentials-dustpan` in `HOME`, where OpenTofu
looks for the helper. A step that sets `TF_CLI_CONFIG_FILE` itself fails
before its program starts.

The steps of a phase share one `HOME`. OpenTofu prefers a helper with a
version in its name. So the launcher refuses a tool step when it finds another
entry whose name starts with `terraform-credentials-dustpan` in
`.terraform.d/plugins` or in the directory of a platform in it. The reason
names the entry. Delete the command that makes this file from the earlier step.
OpenTofu also looks for a helper in the directory that `XDG_DATA_HOME` names. A
tool step of an OpenTofu job that sets this variable fails before its program
starts.

A hook step runs as the same user as a tool step, with the same `HOME` and the
same checkout. The launcher gives it no credential, but its commands can change
what the next tool step runs: the code in the checkout, a provider in
`.terraform.d/plugins`, or a git hook that `.gitconfig` names. That code runs in
the tool step and can read its credentials. So run only commands that you trust
in a hook step.

The step user must be able to run the launcher binary, and must not be able to
replace it. With a separate step user, the launcher refuses a tool step of an
OpenTofu job when the step user owns or can write the binary or a directory of
its path. Give the binary to another user
with the mode 0711, as `copy` does.

### Masks

The launcher replaces each secret value that it holds with `[masked]` in the
log of each step, also when the value arrives in two reads or two chunks. A
value shorter than 4 bytes is not masked. In this release, the launcher masks
the handoff token.

### Timeouts, cancels and signals

At the timeout of a step, at a cancel of the job, and when the launcher gets
`SIGTERM` or `SIGINT`, the launcher sends `SIGINT` to the process group of the
step. After the grace period it sends `SIGKILL`. The grace period is
10 minutes for a step that changes resources and 10 seconds for any other
step. A step with no timeout has a timeout of 1 hour.

When the claim ends under the launcher, the launcher sends `SIGKILL` to the process group at
once, reports nothing more, and stops with the exit code 69.

## Exit codes

The runner reads the exit code to decide what to do with the claim.

| Code | Meaning | The runner |
| --- | --- | --- |
| 0 | The phase ended, and the server has its outcome, also a failure. | Deletes the Job or the sandbox. |
| 64 | The command line is not valid. | Releases the claim. |
| 65 | No valid handoff token, or the session exchange failed. No step started. | Releases the claim. |
| 66 | The server refused the release of the launcher. No step started. | Releases the claim. |
| 67 | The place is not safe. The secrets directory is not in memory, or the work directory is not an absolute path. Or the launcher has a capability that it must not have, or it cannot read its capability sets. Or, in the mode `forward`, the proxy socket does not answer or the address is in use. No step started. | Releases the claim. |
| 68 | The launcher has no code for the steps, or a cancel or a stop ended the work on it. It reported the failed phase with the reason (see [The code of a job](#the-code-of-a-job)). No step started. | Lets the claim expire. |
| 69 | The claim ended under the launcher. | Deletes the Job or the sandbox. |
| 70 | The launcher could not report the end of the phase. | Lets the claim expire. |
| 71 | An error in the launcher. | Lets the claim expire. |

A helper mode stops with 0 when it answered, and with 1 when it failed.

## Not in this release

- **Submodules and large files.** The launcher does not download the code of a
  submodule or a Git LFS object. An assignment with one fails with the exit
  code 68.
- **Credentials.** Before each step of the role `tool`, the launcher asks
  the server for the job token of the step and serves the helper socket in the
  directory of the step. The variable `DUSTPAN_HELPER_SOCKET` names the
  socket. A step of another role gets no socket and no variable. The step log
  shows the mask in place of the token. A tool step whose assignment names a
  profile fails before its program starts, with the reason
  `this launcher release cannot deliver the credentials of profile "<name>"`,
  where `<name>` is the name of the profile. Its log holds the line
  `dustpan-launcher: this launcher release cannot deliver the credentials of
  profile "<name>"`. When the server refuses the credentials, the step fails
  before its program starts, with a reason that starts with `the launcher
  could not give the credentials to the tool step`.
  The guide [Credential files for tool
  steps](../guides/launcher-credentials.md) says what a profile can hold and
  what the launcher does today.
- **Plans.** The launcher does not upload the outputs of a step. A step
  with an output that a later phase of the job needs fails before its
  program starts, with the reason `this launcher release cannot upload
  output "<kind>" that a later phase needs`, where `<kind>` is the kind of
  the first such output. A step whose declared outputs no later phase reads
  runs, and its log holds the line `dustpan-launcher: this launcher release
  does not upload declared outputs`. A phase with a plan to apply fails with
  the reason "this launcher release cannot read the plan of an apply phase".
- **Sweeps.** The launcher does not run a sweep. It stops with the exit
  code 71.
- **Handoffs.** The handoffs `kubernetes` and `vsock` stop the launcher with
  the exit code 65.
- **Step users.** The steps run as the user of the launcher.

## Cleanup mode

The launcher selects one cleanup mode when it starts, and writes it to its log,
to the log of each step and to the step end. The guide
[End the processes that a step leaves](../guides/step-process-cleanup.md) tells
what each mode does.

| Mode | Start line |
| --- | --- |
| `pid1` | `cleanup mode pid1: the launcher ends every process of its namespace after each step.` |
| `subreaper` | `cleanup mode subreaper: a process of a step can stay after a crash of the launcher.` |
| `process-group` | `cleanup mode process-group: a process that leaves the process group of the step can stay.` |

The step end has two fields:

| Field | Value |
| --- | --- |
| `cleanupMode` | `pid1`, `subreaper` or `process-group`. The server refuses a step end with another value, or with none. |
| `sweepFailure` | Empty when the sweep succeeded. Else `subreaper`, `survivor`, `cap-rounds`, `cap-time`, `proc` or `helper`. The server refuses another value. |

For each process that a sweep ends, the launcher writes one line to the log of
the step: `the process sweep ended process <pid> (<comm>).` A failed sweep
writes `the process sweep left <n> processes.`,
`the process sweep stopped at its cap of 64 rounds.` or
`the process sweep stopped at its cap of 5 seconds after <n> rounds.` A failed
subreaper call on Linux writes `the launcher could not set the child subreaper
flag: <error>.` and refuses the first step.

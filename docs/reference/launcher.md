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
| `dustpan-launcher forward --listen <address> --socket <path>` or `dustpan-launcher forward --listen <address> --vsock-port <port>` | Runs the forwarder of a sandbox that has no network. It carries each connection from a loopback address to the job proxy, over a Unix socket or over a vsock port of the host. It takes exactly one of the two targets. The port is a number from 1024 to 1073741823 or from 2147483648 to 4294967294. Firecracker reserves the ports between them for the connections that the host opens. |
| `terraform-credentials-dustpan get <host>` | The credentials helper of OpenTofu. |
| `git-credential-dustpan get` | The git credential helper of the git credential mode `forge`. |
| `dustpan-sweep-helper pid1` or `dustpan-sweep-helper subreaper` | The sweep helper of a separate step user. The launcher starts it from `/proc/self/exe` as the step user. The binary refuses each other argument list. Do not start it by hand. |

The two helpers are links to the launcher binary. The launcher selects the
helper from the name of the link. A helper asks the launcher of the step for
a token over the Unix socket that `DUSTPAN_HELPER_SOCKET` names. The helper
of OpenTofu writes `{"token": "..."}` for the host of the server and `{}` for
other hosts. The git helper writes a token only for `https`,
and only for the repository of the job. It compares the path that git sends:
the owner and the name, with an optional `.git` or `.git/info/lfs` and an
optional `/` at the end. It ignores the letter case. It refuses a request for
another repository, a request with no path and a path that is not valid. A
refused request gets no token, and the helper stops with an error. Git sends
the path only when `credential.useHttpPath` is `true`. The helpers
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
   15 minutes. For each call that the server refuses, the launcher logs the
   status and the code of the answer. It does not log the message of the
   answer, because a message can quote the token.
   When the launcher is too old for the server, the log also has the releases
   that the server accepts, for example `the server answered 426
   version-unsupported, and accepts the releases 1.6.x to 1.8.x`. Install a
   launcher of a release in the range. The launcher shows the range only when it
   has exactly this form and at most 32 bytes.
   The log can hold the line `a library wrote a line to the default log, and
   this record leaves out its text`. Its `library_line` is a line of Go source, for
   example `transport.go:2668` when the server sends more bytes than its
   answer names. The launcher does not log these bytes, because they can hold
   a token.
   For a call that gets no valid answer, the log holds the call and the class of
   the failure, for example `the answer is cut off`. When a proxy refuses the
   connection, the log holds the status of its answer. For a 407, check the
   user and the password in `HTTPS_PROXY`. When the class is not known, the log
   says that the text of the error is left out.
4. It renews the claim before the first step, and then at each third of the lease,
   at `POST /runner/v1/session/renew`.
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

After the last step of a destroy of OpenTofu that changes resources, the launcher runs
`tofu state pull` with the environment and the credentials of the step, in the time that
the step has left and for at most 5 minutes. It counts the managed resources and sends the
count with the finish. The state can hold secret values in plain text. It stays in a file
with no name in the work directory, and the log gets only the number:

```text
dustpan-launcher: runs ["tofu" "state" "pull"], and does not show its output
dustpan-launcher: the launcher counted 0 managed resources in the state
```

The largest state is 32 MiB. When the launcher cannot count, the log says why, the step
keeps its result and the finish has no count. When a process that `tofu state pull`
started does not end, the step fails, as for a process of the step itself.

The program runs in the `dir` of the step and with its `env`. It does not follow a step
that reads the state in another place, for example with `tofu -chdir`, or with a script
that changes the directory or sets `TF_WORKSPACE`. Such a destroy of an encrypted state
ends `failed`. Set `dir` and `env` of the step in place of it.

### The recovery file of a changing step

Before and after each step that can change resources, the launcher looks for
a new file `errored.tfstate` in the directory of the step. It opens the file
as the user of the step through the step child, and refuses a link, a pipe, a
directory and a file of another user. The limit is 32 MiB. A file with the
same size and SHA-256 as before the step is not new.

After all processes of the step end, the launcher uploads a new file to
`PUT /runner/v1/session/unstored-state/{step}`. The request proof signs the
SHA-256 of the file. The upload runs also when the step ended with an exit code,
at its timeout, after a cancel or after the claim is lost. The signed finish
reports one of these facts:

| Result | Meaning |
| --- | --- |
| absent | The step left no new file. |
| `kept` | The server has the file, with its size and SHA-256. |
| `lost` | The server does not have the file. `reason` is `too-large`, `not-readable` or `not-accepted`. The size and SHA-256 are present when the launcher read them. |

A missing answer to the upload counts as `lost` with `not-accepted`. After a
step leaves a file, no later step that changes resources starts, also when the
first step has `allowFailure`. The phase finish says failed and carries the
recovery file fact. The launcher never stores the file as a state version and
never logs its content or the path that the step chose.

OpenTofu can also print a state to its error output when it cannot write
`errored.tfstate` (`EmergencyDumpState`). That output can reach the job log.
The launcher masks only the secret values that it has, and it cannot tell such
a state from other output in a safe way. See
[A change with no proof of completion](../guides/runners.md#a-change-with-no-proof-of-completion)
for the operator path.

### The code of a job

When the assignment names a commit, the launcher gets the code before the first
step. When it names none, the steps run in an empty checkout directory, and
the log of the launcher and the log of the first step say so. A phase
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
6. In a plan phase, it refuses code that has an entry at the path of an output.
   It also refuses a link in a directory above the output. Otherwise the
   repository could choose the file that becomes the plan of the phase. Delete or
   rename the entry in the repository.

The launcher renews its claim during this work. A cancel, a lost claim or a stop
of the launcher ends it. After any error, no step starts, and the reason of the
phase starts with `source:`. When the server cannot get the code, for example
because the repository does not exist, the phase has the reason of the server.
The log of the launcher then has only the status and the code `source-failed`.
After an error, the launcher deletes the files that it wrote.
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
restarts while a step ran, it ends the process group of that step before it renews
the claim: another runner can have the work by then. It does so only while
the leader of the step still runs. When the leader has ended, the launcher
sends no signal, because a new process can have the number of the group. It
writes an audit record and a log line that name the step and the number of
processes that may still run. This launcher release runs no sweep, so end
those processes on the host. A step that was still starting is
refused, and the launcher does not start it again.

A phase that already has its code in the checkout does not continue after a
restart, and no step starts. The launcher reports the phase as failed and ends
with exit code 68. With a step user, it ends with exit code 67 and reports
nothing. This is also so when all steps had ended. Read the state of the unit
before you start the job again. When the claim is lost before the launcher has
the new code, the launcher ends with exit code 69, and reports only the result
of the earlier steps (see [The result after the lease](#the-result-after-the-lease)).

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

The launcher does not stop the requests of a step to the metadata service of a
cloud. [Cloud credentials of the
host](../guides/launcher-credentials.md#cloud-credentials-of-the-host) lists what
the launcher stops and what you must close.

A step of the role `tool` of an OpenTofu job also gets `TF_CLI_CONFIG_FILE`.
It names the file `tofu.tfrc` in the directory of the step. The file names the
credentials helper `dustpan` and holds no token. The launcher links itself as
`.terraform.d/plugins/terraform-credentials-dustpan` in `HOME`, where OpenTofu
looks for the helper. A step that sets `TF_CLI_CONFIG_FILE` itself fails
before its program starts.

Each step of an OpenTofu job, also a hook step, gets `TF_FORCE_LOCAL_BACKEND`
with the value `1`. OpenTofu then runs in the step itself when the code has a
`cloud` block. Without the variable, the step starts a second remote run. A step
that sets the variable itself fails before its program starts.

A step of the role `tool` of a Pulumi job gets these variables instead:

| Variable | Value |
| --- | --- |
| `PULUMI_HOME` | The directory `pulumi-home` in the directory of the step. Its file `credentials.json` holds the job token, with mode 0600. |
| `PULUMI_BACKEND_URL` | The URL of the server. |
| `PULUMI_CREDENTIAL_STORE` | `plaintext`: the CLI reads the credentials file. |
| `PULUMI_CREDENTIAL_HELPER` | `none`: the CLI starts no program `pulumi-credential-helper` that it finds on the `PATH`. |

The launcher deletes `pulumi-home` when the step ends. When a step moved or
replaced its directory, or put a file next to it, the launcher cannot be sure
that the token is gone: the phase fails and no later step starts. The launcher
does not find a copy of the token that a step writes to another place, for
example `HOME`, `TMPDIR`, the checkout or the top of the secrets directory. A
later step can read that copy. The plugins stay for the next step:
`pulumi-home/plugins` is a link to `.pulumi/plugins` in `HOME`. The
CLI does not use the plugins in the home directory of the image user. Put a
plugin on the `PATH` of the image if the step must not download it.

A tool step of a Pulumi job that sets `PULUMI_CREDENTIALS_PATH` fails before
its program starts, because the CLI would read another credentials file.

A tool step fails before its program starts when the server gives no job token.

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
`.terraform.d/plugins`, a plugin in `.pulumi/plugins`, or a git hook that
`.gitconfig` names. That code runs in the tool step and can read its
credentials. So run only commands that you trust in a hook step.

The step user must be able to run the launcher binary, and must not be able to
replace it. With a separate step user, the launcher refuses a tool step of an
OpenTofu job when the step user owns or can write the binary or a directory of
its path. Give the binary to another user
with the mode 0711, as `copy` does.

### Masks

The launcher replaces each secret value that it holds with `[masked]` in the
log of each step, also when the value arrives in two reads or two chunks. A
value shorter than 4 bytes is not masked. In this release, the launcher masks
the handoff token, the job token of a tool step, the git token and the content
of each credential file.

The launcher also replaces each token that it holds in its own log: the handoff
token, and the job token and the Git token of each step. It refuses a token of
fewer than 16 characters, because it cannot mask it. For a short handoff token
the exit code is 65. For a short job token or Git token the step fails before it
starts. The tokens of the server and of GitHub are longer.

### Timeouts, cancels and signals

At the timeout of a step, at a cancel of the job, and when the launcher gets
`SIGTERM` or `SIGINT`, the launcher sends `SIGINT` to the process group of the
step. After the grace period it sends `SIGKILL`. The grace period is
10 minutes for a step that changes resources and 10 seconds for any other
step. A step with no timeout has a timeout of 1 hour.

When the claim ends under the launcher, the launcher sends `SIGKILL` to the process group at
once, and stops with the exit code 69. It reports nothing more, except the result of a phase that
changes resources (see "The result after the lease").

### The lease of the claim

The claim has a lease, and each renewal starts it again. The launcher renews the
claim before the first step, and then after each third of the lease. When the
server cannot renew the claim before the first step, no step starts. One renewal
waits for at most 10 seconds. After a renewal that failed, the launcher tries
again after a ninth of the lease.

The launcher does not need the server to see the end of the lease. When no
renewal succeeded for the time of the lease less 5 seconds, the launcher counts
the claim as lost. With the default lease of 90 seconds, that is about 85 seconds
after the last renewal. The log of the launcher then says `the lease of the
claim ends without a renewal: the claim is lost`. The server can give the work
to another runner at the end of the lease, so the step must not run after it.
The launcher sends the kill signal each second until the step ends. It also stops
each call that still waits for the server.
On Linux, the time that the machine was suspended counts too.

If your server is not available for longer, for example during an upgrade, set a
longer `lease` on the runner pool. The longest lease is 10 minutes.

#### The result after the lease

When a step that changes resources began, the launcher still reports the result of the phase after
the claim is lost. Without the result, nobody knows if the change was complete. The launcher sends
only `POST /runner/v1/session/finish`, with `leaseLost: true`. It tries for 15 minutes, with at most
30 seconds between two calls. An answer of the server ends the tries, except 429 and each 5xx. The log of
the launcher says `the server took the result of the phase` or `the server did not take the result of
the phase`. The exit code is 69 in both cases.

The result is a success only when each step ended with success. A step that the
launcher killed makes the result a failure, also with `allowFailure`. A source or
a request for the run variables that failed before the claim was lost also makes the result a failure,
with the same reason.

After a destroy, a success also has the count of the resources when the launcher has one. No count
starts after the claim is lost.

While the claim is live, the launcher sends the normal finish of such a phase again until the server
answers, for at most 15 minutes. For a phase that changes nothing, it stops after 4 retries.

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
| 69 | The claim ended under the launcher. The server can still have the result of a change. | Deletes the Job or the sandbox. |
| 70 | The launcher could not report the end of the phase, or could not renew the claim before the first step. | Lets the claim expire. |
| 71 | An error in the launcher. | Lets the claim expire. |

A helper mode stops with 0 when it answered, and with 1 when it failed.

## The plan of a job

A step of a plan phase can declare outputs: `plan-apply`, the plan file that
the apply phase applies, and `plan-display`, the readable plan. An output has a
path that is relative to the directory of the code location, where the steps
start. In place of a path, `plan-display` can have a program with its arguments.
The program starts in that directory too. For OpenTofu, the server declares the
file `tfplan` as `plan-apply`, and the program `tofu show -json tfplan` for
`plan-display`.

This release refuses a Pulumi preview step that declares its standard output
as `plan-display`. The launcher cannot yet mark all secrets of a profile in
the document. It stops before the step starts. It does not send the document
to the job log or store it as a plan.

**In a plan phase**, the launcher uploads each declared output after the last
step that declares one. It first runs the program of `plan-display`, and the
standard output of the program is the content of the part. The readable plan can
hold secret values in plain text. So the launcher writes neither the output nor
the error text of the program to a log. The program runs as the user of the steps
and gets no credentials.

When a tool step got a secret of a [profile](../guides/profiles-in-jobs.md), the launcher
puts the sensitive mark of OpenTofu on each value of the readable plan that holds the
secret. The plan summary then masks the value. When the launcher cannot do this, it uploads
no plan and the phase fails.

Then the server stores the outputs as one plan. The log of that step names the
program and each part:

```text
dustpan-launcher: runs ["tofu" "show" "-json" "tfplan"] for output plan-display, and does not show its output
dustpan-launcher: uploaded plan-apply: 1519 bytes, sha256 e32dbeb4...
dustpan-launcher: uploaded plan-display: 2306 bytes, sha256 7c1f0a92...
dustpan-launcher: the server stored the plan of the phase
```

**In an apply phase**, the launcher writes `plan-apply` to the same path before
the first step. The directory of the path must exist in the code. The file
has mode 0600, and the user of the steps owns it. When the launcher writes the
file, the log of that step names the ID and the SHA-256 of the plan. Before each
step, the launcher compares the size and the SHA-256 of the file with the values
that the server stored.

An OpenTofu plan file can hold secret values in plain text. The server encrypts
it, and gives it only to the apply phase of the same job. No API route gives it
to a person.

To read the log of a phase, call
`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}/logs/{phase}`.

These are the most frequent reasons of a phase that fails. The log of the step holds the
reason too. In an apply phase, the launcher also records a refusal.

| Reason | Cause | What to do |
| --- | --- | --- |
| `the phase left no output "<kind>" at "<path>"` | The step ended with success and wrote no file. | Read the log of the step. |
| `output "<kind>" at "<path>" has more than 268435456 bytes` | The plan is too large. | Divide the workspace. |
| `the program of output "<kind>" ended with exit code <number>` | The program failed. | Run the program of the log on a plan in a local checkout. |
| `the program of output "<kind>" did not start: <cause>` | The image has no such program. | Add the program to the image. |
| `the program of output "<kind>" failed: <cause>` | The step and the program together took more time than the timeout of the step, or the launcher could not end the program. | Read the cause. For a timeout, increase the timeout of the step. |
| `the step has no time left for the program of output "<kind>"` | The step used all the time of its timeout. | Increase the timeout of the step. |
| `the program of output "<kind>" is not valid` | The output has a program that the launcher does not run, or the phase declares the output two times. | Update the server and the launcher to the same release. |
| `the launcher could not write output "<kind>" to its work directory` | The disk of the launcher is full. | Increase the storage of the launcher. |
| `the directory of the step could not be removed` | The step or its program moved or replaced its directory, or left an entry beside it. | Correct the step. It must not change the directory that holds its credential files. |
| `the program of output "<kind>" wrote nothing` | The program ended with success and no output. | Run the program of the log on a plan in a local checkout. |
| `output "<kind>" has more than 268435456 bytes` | The readable plan is too large. | Divide the workspace. |
| `the launcher did not read the complete output "<kind>"` | The output did not end in time after the program. | Start the job again. |
| `this launcher release cannot upload output "<kind>"` | The step declares an unknown output. | Update the launcher. |
| `the launcher could not store the plan of the phase: the plan file is not usable` | The path holds a link out of the checkout, a pipe, a directory or a file of another user. Or the checkout itself is a link. | Delete it from the source, or correct the step that made it. |
| `the launcher could not store the plan of the phase: the plan file could not be read` | The disk gave an error, or the file became shorter during the upload. | Read the log of the launcher. Make sure that no process of the step still writes to the file. |
| `the launcher could not store the plan of the phase: the server did not accept the call` | The server refused the upload, for example because the file changed after the launcher made its hash. | Read the log of the launcher. It has the status and the code of the answer. |
| `the launcher could not store the plan of the phase: the call to the server failed` | The launcher got no complete answer, or an answer 429 or 5xx. | Read the log of the launcher. Then do a check of the network and the proxy between the launcher and the server. |
| `the launcher could not read the plan to apply: the plan file is not usable` | The path holds a link out of the checkout, a pipe, a directory or a file of another user. Or the checkout itself is a link. Or its directory does not exist, or the disk is full. | Delete it from the source, or correct the step that made it, the path or the disk. |
| `the launcher could not read the plan to apply: the plan file could not be read` | The checkout has a file at the path, and the disk gave an error or the file became shorter during the read. | Read the log of the launcher. Then start the job again. |
| `the launcher could not read the plan to apply: the plan file does not exist` | Another process deleted the file after the launcher wrote it. | Make sure that no other process changes the checkout. Then start the job again. |
| `the launcher could not read the plan to apply: the server did not accept the call` | The server refused the download. | Read the log of the launcher. It has the status and the code of the answer. |
| `the launcher could not read the plan to apply: the call to the server failed` | The launcher got no complete answer, or an answer 429 or 5xx. | Read the log of the launcher. Then do a check of the network and the proxy between the launcher and the server. |
| `the file "<path>" is not the plan of the plan phase` | The checkout holds another file at the path, or a step changed the plan. | Delete the file from the source, or correct the step. Then start the job again. |
| `the server sent a plan with another SHA-256 than the plan of the plan phase` | The blob store or the connection changed the plan. | Start the job again. If it occurs again, do a check of the blob store. |

When the state changed after the start of the plan phase, the server stores no
plan and fails the phase. This also applies to a job that only plans. The
launcher ends with the exit code 69. Start the job again.

## Run variables

A job can hold run variables: the values that a person gives with `-var` or
`-var-file`. The launcher asks the server for them before the first step,
after the code of the job is in the checkout. When the code fails, the launcher
does not ask for them. It writes them to the file `run.tfvars` in the directory of the step, on
the memory volume, with mode 0600. It adds `-var-file=<path>` after the word
`plan`. The file goes away when the step ends.

Only a step of the role `tool` that runs `tofu plan` in a plan phase gets the
file. `tofu init`, `tofu show` and a hook step do not get it. The program must be
`tofu`, with or without a path. Only options such as `-chdir=<directory>` can be
between the program and the word `plan`.

The launcher masks the variables in the log of each step of the job. It masks the
whole value as OpenTofu writes it, and each string in it. It also masks each line
of a string with more than one line, and each string in a string that is a JSON
object or list, because OpenTofu prints these parts one at a time. The mask has
these limits:

- A text of less than 4 bytes is not masked.
- A number, `true`, `false` and `null` are not masked, also inside JSON.
- The key of an object or a map is not masked when it is an OpenTofu identifier,
  for example `password`. Do not use a secret as a key.
- A value that a program divides is not masked, for example a value with spaces
  in an error message that OpenTofu wraps to the width of the terminal.
- A value that the code makes from a variable is not masked, for example an
  encoded secret. The variables can also be in the plan that the job stores.
- An old value that the state holds is not masked when the variable has a new
  value.

The phase fails and no step starts in these cases:

| Reason in the phase | Cause |
| --- | --- |
| `the assignment has run variables and no step that runs tofu plan` | No step can take the variables. |
| `run variables: ask for the run variables: ...` | The server did not give the variables. |
| `run variables: check the run variables: ...` | A name or a value is not valid, or a limit is exceeded. The limits are 256 bytes for a name, 64 KiB for the file, 3840 texts to mask, and 64 KiB for one text. A string can give more than one text, and each of its lines gives one. The signs `<`, `>` and `&` can need six bytes each in a text to mask. A quote and a backslash can need four, and a new line three. |

A reason can name a variable. It never holds a value.

## Not in this release

- **Submodules and large files.** The launcher does not download the code of a
  submodule or a Git LFS object. An assignment with one fails with the exit
  code 68. When the source filter of the namespace leaves them out, the job
  continues: a submodule is an empty directory, and a Git LFS file is its
  pointer file. The log of the first step that starts names each one before the
  program starts, with at most 50 paths. A plan that is made with missing files
  can propose to delete resources, so read these lines before you approve it:

  ```text
  dustpan-launcher: the code of this job is not complete: 1 submodule(s) and 1 Git LFS file(s) have no content. [...]
  dustpan-launcher: no content: submodule "modules/net"
  dustpan-launcher: no content: Git LFS file "data/zones.json"
  ```
- **Credentials.** Before each step of the role `tool`, the launcher asks
  the server for the job token of the step and serves the helper socket in the
  directory of the step. The variable `DUSTPAN_HELPER_SOCKET` names the
  socket. A step of another role gets no socket and no variable. The step log
  shows the mask in place of the token. When the server refuses the
  credentials, the step fails before its program starts, with a reason that
  starts with `the launcher could not give the credentials to the tool step`.
- **Profiles.** A tool step of a job with a profile gets the variables, the
  files and the OpenTofu values of the profile. The step log names each profile
  and its revision, and shows the mask in place of each secret. The launcher
  refuses a variable that changes how a program starts, a variable that the step
  sets too, more than 256 variables, and a value of more than 32,768 bytes. The
  step then fails before its program starts. The launcher adds
  `-var-file=<step directory>/profile.tfvars.json` after the command of `tofu
  plan`, `refresh`, `destroy` and `apply`, and not to an apply of a saved plan.
  The guide [Give a profile to the jobs of a
  workspace](../guides/profiles-in-jobs.md) shows how to use it. The guide
  [Credential files for tool steps](../guides/launcher-credentials.md) has the
  rules of the files.
- **Apply jobs.** The launcher applies a stored plan (see
  [The plan of a job](#the-plan-of-a-job)), but the server does not start an
  apply job on a runner yet.
- **Sweeps.** The launcher does not run a sweep. It stops with the exit
  code 71.
- **Handoffs.** The handoffs `kubernetes` and `vsock` stop the launcher with
  the exit code 65.
- **Step users.** By default, the steps run as the user of the launcher. Only a
  Firecracker or a gVisor coordinator can set another user. See
  [Run the steps of a phase as a separate user](../guides/runner-step-user.md).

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

---
version: 5
---

Issue: #4845.

## Why

**Persona: platform engineer with a runner pool.** The engineer runs OpenTofu jobs on a self-hosted runner. The job uses a profile with a credential file, for example a cloud key file. The engineer wants the tool step to get the file and the OpenTofu credentials helper to work. No credential may go into a variable, a flag or a log.

ADR 134 decisions 7 and 11 give these rules. No code on main applies them. Evidence (main at the merge base of this branch):

- (read only) `pkg/launcher/run/step.go` `refuseStep` fails a tool step whose assignment names a profile: "this launcher release cannot deliver the credentials of profile %q".
- `git grep -n 'PathSessionCredentials' origin/main -- pkg/launcher cmd/dustpan-launcher` gives no output. The launcher never asks for the credentials of a step.
- `git grep -n -E 'net.Listen\("unix"|ListenUnix|GetsockoptUcred' origin/main -- '*.go'` gives no output. The helper socket has a client (`pkg/launcher/helper`), but no server.
- (read only) `pkg/launcher/credentials.go` defines `SocketHelper`, `ModeSocket`, `DirProfile` and `OpenTofuAnswer`. No production code calls them.
- (read only) `internal/api/runnerapi/session_credentials.go` answers `Files: nil` today. The server fill of the profile files is not in this change (Q3).
- (read only) `pkg/profile/exports.go` `checkExports` accepts the key `files` and checks nothing in it. `exports.files` has no schema on main.

The user path this change must make work:

1. **Profile save.** The engineer saves a profile with an `exports.files` entry. The entry names its file name, its variable and its content. The save refuses a variable that is not on the allowlist.
2. **Job open.** The engineer starts a run with a profile whose consumer is the launcher.
3. **Before each tool step.** The launcher asks the session for the credentials of the step. Children with the step credential write each credential file in the step directory and bind the helper socket, one operation for each child. The variable of each file holds its path.
4. **Tool step.** OpenTofu calls `terraform-credentials-dustpan get <host>`. The helper asks the socket. The launcher checks the user ID of the peer, and answers the job token for the server host only.
5. **Step end.** The launcher closes the listener. A child with the step credential removes the step directory with the socket and the files. The step end carries one denial count for each reason.
6. **Docs.** The NEW guide `docs/guides/launcher-credentials.md` tells the engineer what a tool step gets, where, and what works today. `docs/reference/profiles-api.md` gives the schema of `exports.files`.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The variable of a file is not on the allowlist. | The save answers 400: `exports.files.<name>.variable <value> is not a credential file variable. Use one of the list in the guide.` | `curl` of the profile, in the guide |
| `--secrets-dir` holds a `:`. | The launcher ends with `ExitUsage`: `--secrets-dir must not hold ":".` | `dustpan-launcher run --help` |
| The bind child sends a descriptor that is not the expected listener. | The launcher ends with `ExitSandbox`: `the helper listener is not valid: <check>.` | `dustpan-launcher run --help` |
| The kernel gives no peer credentials. | The launcher ends with `ExitSandbox`: `the launcher cannot read the user ID of a socket peer.` | `uname -r` in the image |
| A credential file name or variable is not valid. | The step fails before its start. The step end gives `credential file <n> of profile <name> is not valid: <reason>.` | `curl` of the profile, in the guide |
| The step directory cannot be removed. | No later step starts. The reason text is the one of `launcher-step-user`. | `curl` of the job, in the guide |
| The helper gets no answer, because the peer user is not the step user. | The helper ends with an error. The job shows one denial entry for the step, with a count for each reason (Q2). | `curl` of the job, in the guide |

## What Changes

- `exports.files` gets a schema. Each entry has a file name, a `variable` and a `content`. The save checks the file name, the variable and the content reference (Q6).
- One shared rule `profile.CheckFileVariable` accepts only the names of a fixed allowlist of credential file variables. The profile save and the launcher both call it (Q1).
- Before each step of the role `tool`, the launcher calls the session route for credentials. It is the one source of the token and of the profile files.
- The `mkdir` and `write` operations of the child of `launcher-step-user` write each profile file at `<step directory>/profile/<name>` through `os.Root`. The file has mode 0600 and the step user as owner from its creation (Q5).
- The step directory is `s-<index>` of `launcher-step-user`, mode 0700, on the memory volume. That change owns the step root, the child and its operations. This change does not define them again. Nothing goes in `--work-dir`.
- The launcher sets the variable of each file to its path. It adds each whole file content and the token to the masks.
- The `bind` operation binds the helper socket at `<step directory>/helper.sock`, sets mode 0600 with `fchmodat`, and sends the listener over its standard output. The launcher checks the listener before use. The launcher answers one request on each connection, only to a peer whose user ID is the step user.
- The launcher checks each request again at the boundary: size, unknown fields, kind and host. It answers with `OpenTofuAnswer`.
- Each refused connection closes with no answer. The launcher counts the denial under one of five reasons. The step end carries one count for each reason (Q2). A failed audit write answers 503, and the launcher sends the step end again.
- At the step end, the removal of `launcher-step-user` removes the step directory with the socket. A failed removal starts no later step.
- A start self-test of the peer credentials (`ExitSandbox`) and a refusal of `:` in `--secrets-dir` (`ExitUsage`). The length limit of `--secrets-dir` is `ErrSecretsDirLong` of `launcher-step-user`.
- The NEW guide `docs/guides/launcher-credentials.md`, the `exports.files` section of `docs/reference/profiles-api.md`, and e2e steps.

Not in this change:

- The OpenTofu configuration file, the Pulumi credentials file and the Git configuration of a step. A later change writes them. Until then, the real OpenTofu CLI does not call the helper (Q7).
- `exports.variables`, `exports.opentofu` and `exports.pulumi` of a profile.
- The renewal of a token file (ADR 203 decision 7).
- The server fill of `Files` in the credentials answer. `refuseStep` stays for a step with a profile until it lands (Q3).
- A Git forge token. No protocol field carries one, so the Git kind gets no token.
- The definition of the step root, the per-step directory, the child `dustpan-step-child`, its operations `mkdir`, `write` and `bind`, the volume mode check (`ErrVolumeMode`) and the `--secrets-dir` length limit of 55 bytes. `launcher-step-user` owns them (lead, 2026-12-06).

## Depends on

- `launcher-step-user` (PR #4817). It defines the step root, the per-step directory, the child `dustpan-step-child`, its operations and the removal with `ErrStepDirRemove`. This change uses them through `stepIdentity`.
- The order is `launcher-step-user` (#4817), then this change, then `launcher-coordinator-step-user` (PR #4825). `launcher-step-user` defines `runner.StepUserCapabilities()`, the capability set and `runner.CheckLauncherCapabilities` with its error text. `launcher-coordinator-step-user` builds on this change and is not a dependency of it. This change owns the helper-socket part of the child model, with its own requirement and task 1.17 (lead, 2026-12-06).
- `launcher-namespace-sweep`, part 1 and part 2. Part 1 sweeps the processes of a step after each step. Part 2 does it for a separate step user. Its reap rule names the `dustpan-step-child` processes, and the group kill goes only through `dustpan-step-child`. Task 2.4 is gated on both (task 0.4).
- `130-138-launcher-steps-execution` (the step start and the step end).
- This change does not repeat their scope.

## Split (lead, 2026-12-08)

The step wiring of this change waits for `launcher-namespace-sweep` part 2 (its gate 0.3 waits for `launcher-step-user`). To merge the built and tested parts now, the change is split:

- This change keeps the profile schema and the allowlist, the writer of the credential files, the helper server with its checks and limits, the denial record of the step end, the start checks and the guide.
- The change `launcher-helper-socket-part2` holds the step wiring: the call of the credentials route before each tool step, the start of the helper, the masks of the contents, the removal at the step end, the capability call, and their tests and e2e steps. It holds the gate on `launcher-namespace-sweep`.
- The requirements of the step wiring moved with them to the delta spec of `launcher-helper-socket-part2`.

## Usability

- A tool step finds its files and the socket with no setup. The variables name the paths.
- A hook step finds no socket and no file. The guide says so.
- Each refusal names the value, the reason and one command.
- The launcher logs the path of the socket and the names of the files, never their content.
- The guide says what works today. The launcher refuses a step with a profile until the server fills `Files`. The real OpenTofu CLI does not call the helper until a later change writes its configuration file.
- The guide says that the mask is the whole content of a file. A field of the file that a step prints alone, for example with `jq`, is not masked.
- The guide says that the denial counts reach the audit log only through the step end. A launcher that ends with `ExitUnreported` or a crash sends no step end, and its denials are lost.
- Task 3.4 records the usability check of this path.

## ADR check

Quotes are from `docs/adr/` on main. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 134: The launcher contract.** Changed by: ADR 199 (decisions 4 and 6), ADR 330 (decision 6), ADR 414 (decisions 2, 5, 9, 11). Current rule: "this ADR, with ADR 199, 330, 414". "(owner)" marks decisions 1, 5, 7 and 9.

- Decision 7 (owner): "The helper asks the launcher over a Unix socket in the directory of the step. The launcher answers the job token for the host of the server only, and `{}` for any other host". This change implements it. No conflict.
- Decision 7 (owner): "The launcher writes each credential file of the profile ... The profile names the variable that points to the file ... The variable holds the path." This change implements it. The child of the launcher writes the file. No conflict.
- Decision 11: "creates the directory of each step, its credential files, the helper socket and the checkout, and gives them to the step user and its group (`launcher.StepUser.Owner`) before it writes a credential". A child with the step credential makes each file, so each file has the step user as owner from its creation (Q5, lead, 2026-12-06).
- Decision 11: "The launcher answers on the socket only a peer whose user ID, from the credentials of the socket, is the step user." This change implements it. No conflict.
- Decision 11: "answers on the helper socket only during a step of the role `tool`. A hook step after a tool step finds no credential." This change implements it.
- Decision 11 accepted risk: "A process that a tool step starts and leaves running can ask the helper socket while that step runs." No change. The sweep of `launcher-namespace-sweep` ends such a process after the step. This change depends on it, so a daemon left by a step does not live into a later step.
- Decision 3: "No flag carries a credential". This change adds no flag.

**ADR 133: The runner protocol.** Changed by ADR 204, 350, 386. Decision 12 (owner): "The launcher asks for the credentials of each step of the role `tool` through its session. The server answers the job token ... and the credential files of the profile." This change makes the launcher ask. No conflict.

**ADR 203: Profiles.** Current rule: "this ADR, with ADR 210, 222, 225, 241, 286, 300, 353, 392, 413". Decision 6: "`exports.files`, and the default exports of each block with `export: true`. The launcher writes each one on its memory-backed volume and sets the variable to the path". This change gives `exports.files` its schema. It does not change the delivery. No conflict. Decision 7 (renewal) is out of scope.

**ADR 330.** Decision 5: the launcher consumer never gets `exports.proxy`. The allowlist of Q1 holds no proxy and no CA variable. No conflict.

**ADR 101 decision 10:** no credential in a variable. A variable holds only a path. No conflict.

**ADR 414.** "The launcher starts it with the `CAP_SETUID` and `CAP_SETGID` that ADR 134 decision 11 already needs." This change adds no capability. No conflict.

**ADR 250** (owner). Changed by ADR 382 (decision 3), ADR 396 (decision 5). Decision 3: "Every denial and every use of a privilege goes to the audit log." Each step with a socket denial gives one audit entry `runner.helper.denied`. The entry names each reason with its count (Q2).

rg used: `rg -l -i 'helper socket|SO_PEERCRED|peer' docs/adr` gives 0134. `rg -l 'exports.files' docs/adr` gives 0200, 0203, 0209. `rg -n 'helper.sock|CredentialFile' openspec` gives no output outside this change.

## Open questions

Open questions: none. The lead answered Q1 to Q7 on 2026-12-06. Each answer is below, with the question it closes.

- **Q1. The rule for the variable of a credential file.** Answer (lead, 2026-12-06): an allowlist, not a denylist. One shared function `profile.CheckFileVariable` in `pkg/profile` accepts only these names: `AWS_SHARED_CREDENTIALS_FILE`, `AWS_WEB_IDENTITY_TOKEN_FILE`, `GOOGLE_APPLICATION_CREDENTIALS`, `KUBECONFIG`, `ARM_CLIENT_CERTIFICATE_PATH`, `ARM_CLIENT_ID_FILE_PATH`, `ARM_CLIENT_SECRET_FILE_PATH` and `ARM_OIDC_TOKEN_FILE_PATH`. Each name holds only the path of a credential file. The catalog of code rules (`docs/reference/code-rules.md`) records each name with its source. The profile save and the launcher refuse each other name. A new name needs its source and a test row.
- **Q2. The record of a socket denial.** Answer (lead, 2026-12-06): the step end carries one count for each reason. The reasons are an enum: `peer`, `peercred`, `request`, `limit` and `deadline`. The server checks each reason and refuses an unknown one. It writes one audit entry `runner.helper.denied` for each step with a count above 0. The entry names each reason with a count above 0. One denial cannot hide another.
- **Q3. Reachability.** Answer (lead, 2026-12-06): keep `refuseStep` for a step with a profile until the server fills `Files`. Lifting it now would run a step with no files and no error.
- **Q4. Limits.** Answer (lead, 2026-12-06): at most 64 files, 64 KiB for each file and 1 MiB in total. A request has at most 1 KiB, the read deadline is 5 s, and at most 16 connections are open. Each limit gets a test at the limit and a test one over it. Connection 17 counts as a denial with the reason `limit`. A close at the deadline counts as a denial with the reason `deadline`.
- **Q5. The owner of the step directory and its files.** Answer (lead, 2026-12-06): each action as the step user runs in a short-lived child with the step credential. Each file is made by a child with the step credential (lead, 2026-12-06). So each file has the step user as owner from its creation, with no `fchown` and no `CAP_CHOWN`. The launcher keeps only `CAP_SETUID` and `CAP_SETGID`. The launcher gets no `CAP_DAC_OVERRIDE`.
- **Q6. The schema of `exports.files`.** Answer (lead, 2026-12-06): this change defines it. Each entry names its file name and its variable. The save checks the variable with `profile.CheckFileVariable`.
- **Q7. What works today.** Answer (lead, 2026-12-06): the guide says what works today, and section 3 has a usability check.

Considered and answered:

- Does the peer check use the user ID only? Yes. ADR 134 decision 11 names "user ID". The group ID and the PID are not part of the check.
- What user does the check compare with when no step user is set? The launcher user ID. The check runs in both cases.
- Does a hook step get the socket? No (ADR 134 decision 11).
- Can a credential file run code? Yes. An AWS profile can name `credential_process`. A kubeconfig can name an `exec` plugin. A Google credential configuration can name an executable source. So `profile:write` gives the right to run code in the tool steps of the attached units. This is an accepted risk (lead, 2026-12-06). The guide and the catalog of code rules say so.
- Is `LANG` on a list? No. The allowlist replaces the denylist, so the earlier entry for `LANG` is gone.
- Where do the denials go when no step end is sent? Nowhere. The guide says so.
- Where is the socket? In `s-<index>`, mode 0700, with the node at mode 0600 (lead, 2026-12-06). This replaces an earlier layout with a socket directory of its own.
- Can a third user find the step root? No. The volume directory has mode 0711, and the step root name has 128 random bits. A user that learns the name can only cause a fail-closed denial.
- Can denials be lost behind a 204? No. A failed audit write answers 503, and the launcher sends the step end again.

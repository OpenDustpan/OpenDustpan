---
version: 1
---

## Why

**Persona: platform engineer with a runner pool.** The engineer runs OpenTofu jobs on a self-hosted runner. The job uses a profile with a credential file, for example a cloud key file. The engineer wants the tool step to get the file and the OpenTofu credentials helper to work. No credential may go into a variable, a flag or a log.

ADR 134 decisions 7 and 11 give these rules. No code on main applies them. Evidence (main at the merge base of this branch):

- (read only) `pkg/launcher/run/step.go` `refuseStep` fails a tool step whose assignment names a profile: "this launcher release cannot deliver the credentials of profile %q".
- `git grep -n 'PathSessionCredentials' origin/main -- pkg/launcher cmd/dustpan-launcher` gives no output. The launcher never asks for the credentials of a step.
- `git grep -n -E 'net.Listen\("unix"|ListenUnix|GetsockoptUcred' origin/main -- '*.go'` gives no output. The helper socket has a client (`pkg/launcher/helper`), but no server.
- (read only) `pkg/launcher/credentials.go` defines `SocketHelper`, `ModeSocket`, `DirProfile` and `OpenTofuAnswer`. No production code calls them.
- (read only) `internal/api/runnerapi/session_credentials.go` answers `Files: nil` today. The server fill of the profile files is not in this change (Q3).

The user path this change must make work:

1. **Job open.** The engineer starts a run with a profile whose consumer is the launcher.
2. **Before each tool step.** The launcher asks the session for the credentials of the step. It writes each credential file of the profile in the step directory. It sets the variable of each file to its path and starts the helper socket.
3. **Tool step.** OpenTofu calls `terraform-credentials-dustpan get <host>`. The helper asks the socket. The launcher checks the user ID of the peer, and answers the job token for the server host only.
4. **Step end.** The launcher closes the socket and removes the step directory.
5. **Docs.** The NEW guide `docs/guides/launcher-credentials.md` tells the engineer what a tool step gets, and where.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| The socket path is too long. | The launcher ends with `ExitUsage` before the handoff: `the helper socket path is <n> bytes; the limit is 107. Use a shorter --secrets-dir.` | `dustpan-launcher run --help` |
| The kernel gives no peer credentials. | The launcher ends with `ExitSandbox`: `the launcher cannot read the user ID of a socket peer.` | `uname -r` in the image |
| A credential file name or variable is not valid. | The step fails before its start. The step end gives `credential file <n> of profile <name> is not valid: <reason>.` | `curl` of the profile, in the guide |
| The helper gets no answer, because the peer user is not the step user. | The helper ends with an error. The job shows one denial entry for the step (Q2). | `curl` of the job, in the guide |

## What Changes

- Before each step of the role `tool`, the launcher calls the session route for credentials. It is the one source of the token and of the profile files.
- The launcher writes each profile file at `<step directory>/profile/<name>` through `os.Root`. It creates the file with mode 0600, sets the owner before the first byte, and checks both with `fstat`.
- The launcher sets the variable of each file to its path. The shared rule `profile.CheckFileVariable` refuses variables that change the start of a process or the tool (Q1).
- The launcher adds each file content and the token to the masks.
- A helper socket server listens at `<step directory>/helper.sock` during a tool step only. It answers one request on each connection, only to a peer whose user ID is the step user.
- The server checks each request again at the boundary: size, unknown fields, kind and host. It answers with `OpenTofuAnswer`.
- Each refused connection closes with no answer. The launcher records the denial (Q2).
- A start self-test of the peer credentials and a check of the socket path length. They end the launcher with `ExitSandbox` and `ExitUsage`.
- The NEW guide `docs/guides/launcher-credentials.md` and an e2e step.

Not in this change:

- The OpenTofu configuration file, the Pulumi credentials file and the Git configuration of a step. A later change writes them.
- `exports.variables`, `exports.opentofu` and `exports.pulumi` of a profile.
- The renewal of a token file (ADR 203 decision 7).
- The server fill of `Files` in the credentials answer. `refuseStep` stays for a step with a profile until it lands (Q3).
- A Git forge token. No protocol field carries one, so the Git kind gets no token.

## Depends on

- `launcher-step-user` (PR #4817). This change creates the files, the directory and the socket through its `stepIdentity`.
- `130-138-launcher-steps-execution` (the step start, the step end and the step directory).
- This change does not repeat their scope.

## Usability

- A tool step finds its files and the socket with no setup. The variables name the paths.
- A hook step finds no socket and no file. The guide says so.
- Each refusal names the value, the reason and one command.
- The launcher logs the path of the socket and the names of the files, never their content.

## ADR check

Quotes are from `docs/adr/` on main. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 134: The launcher contract.** Changed by: ADR 199 (decisions 4 and 6), ADR 330 (decision 6), ADR 414 (decisions 2, 5, 9, 11). Current rule: "this ADR, with ADR 199, 330, 414". "(owner)" marks decisions 1, 5, 7 and 9.

- Decision 7 (owner): "The helper asks the launcher over a Unix socket in the directory of the step. The launcher answers the job token for the host of the server only, and `{}` for any other host". This change implements it. No conflict.
- Decision 7 (owner): "The launcher writes each credential file of the profile ... The profile names the variable that points to the file ... The variable holds the path." This change implements it. No conflict.
- Decision 11: "creates the directory of each step, its credential files, the helper socket and the checkout, and gives them to the step user and its group (`launcher.StepUser.Owner`) before it writes a credential". Each file gets its owner before its first byte. The step directory goes to the step user last (Q5, lead, 2026-12-06).
- Decision 11: "The launcher answers on the socket only a peer whose user ID, from the credentials of the socket, is the step user." This change implements it. No conflict.
- Decision 11: "answers on the helper socket only during a step of the role `tool`. A hook step after a tool step finds no credential." This change implements it.
- Decision 11 accepted risk: "A process that a tool step starts and leaves running can ask the helper socket while that step runs." No change. The ADR 414 sweep applies.
- Decision 3: "No flag carries a credential". This change adds no flag.

**ADR 133: The runner protocol.** Changed by ADR 204, 350, 386. Decision 12 (owner): "The launcher asks for the credentials of each step of the role `tool` through its session. The server answers the job token ... and the credential files of the profile." This change makes the launcher ask. No conflict.

**ADR 203: Profiles.** Current rule: "this ADR, with ADR 210, 222, 225, 241, 286, 300, 353, 392, 413". Decision 6: `exports.files` is written on the volume and the variable is set to the path. No conflict. Decision 7 (renewal) is out of scope.

**ADR 330.** Decision 5: the launcher consumer never gets `exports.proxy`. Q1 refuses the proxy and CA variables as file variables. No conflict.

**ADR 101 decision 10:** no credential in a variable. A variable holds only a path. No conflict.

**ADR 250** (owner). Changed by ADR 382 (decision 3), ADR 396 (decision 5). Decision 3: "Every denial and every use of a privilege goes to the audit log." Each step with a socket denial gives one audit entry `runner.helper.denied` (Q2).

rg used: `rg -l -i 'helper socket|SO_PEERCRED|peer' docs/adr` gives 0134. `rg -l 'exports.files' docs/adr` gives 0200, 0203, 0209. `rg -n 'helper.sock|CredentialFile' openspec` gives no output.

## Open questions

Open questions: none. The lead answered Q1 to Q5 on 2026-12-06 and accepted each recommendation. Each answer is below, with the question it closes.

- **Q1. The rule for the variable of a credential file.** Answer (lead, 2026-12-06): one shared function `profile.CheckFileVariable` in `pkg/profile`. The profile save calls it, and the launcher calls it again. The rule is the pattern `^[A-Z][A-Z0-9_]{0,63}$` plus a fixed denylist, recorded in the catalog of code rules (`docs/reference/code-rules.md`). The denylist has two prefix rules: `DUSTPAN_` and `LD_`. The prefix `DUSTPAN_` covers `DUSTPAN_JOB_ID`, `DUSTPAN_PHASE`, `DUSTPAN_STEP`, `DUSTPAN_UNIT`, `DUSTPAN_NAMESPACE`, `DUSTPAN_COMMIT`, `DUSTPAN_SERVER_URL`, `DUSTPAN_SWEEP_REPORT` and `DUSTPAN_HELPER_SOCKET`. The prefix `LD_` covers `LD_PRELOAD`, `LD_LIBRARY_PATH` and `LD_AUDIT`. The denylist has these exact names: `PATH`, `HOME`, `TMPDIR`, `LANG`, `TF_CLI_CONFIG_FILE`, `PULUMI_HOME`, `PULUMI_BACKEND_URL`, `GIT_CONFIG_GLOBAL`, `SSL_CERT_FILE`, `NODE_EXTRA_CA_CERTS`, `REQUESTS_CA_BUNDLE`, `AWS_CA_BUNDLE`, `HTTPS_PROXY`, `HTTP_PROXY` and `NO_PROXY`. The pattern refuses the lower-case names `https_proxy`, `http_proxy` and `no_proxy`. The rule is not `job.IsCredentialEnv`, which matches `_CREDENTIALS`.
- **Q2. The record of a socket denial.** Answer (lead, 2026-12-06): the step end carries a denial count and the first reason. The server writes one audit entry `runner.helper.denied` for each step with a denial.
- **Q3. Reachability.** Answer (lead, 2026-12-06): keep `refuseStep` for a step with a profile until the server fills `Files`. Lifting it now would run a step with no files and no error.
- **Q4. Limits.** Answer (lead, 2026-12-06): at most 64 files, 64 KiB for each file, 1 MiB in total; a request of at most 1 KiB; a read deadline of 5 s; at most 16 open connections. Each limit gets a test at the limit and a test one over it.
- **Q5. The owner of the step directory.** Answer (lead, 2026-12-06): each file gets its owner before its first byte. The step directory goes to the step user last. The launcher gets no `CAP_DAC_OVERRIDE`.

Considered and answered:

- Does the peer check use the user ID only? Yes. ADR 134 decision 11 names "user ID". The group ID and the PID are not part of the check.
- What user does the check compare with when no step user is set? `StepUser.Owner(launcher).UID`, which is the launcher user. The check runs in both cases.
- Does a hook step get the socket? No (ADR 134 decision 11).

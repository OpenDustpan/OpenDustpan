---
version: 5
---

Issue: #4843.

## Why

**Persona: runner operator.** A runner operator runs jobs in a Firecracker microVM or a gVisor container. Some run them in a pod that gives the launcher `CAP_SETUID` and `CAP_SETGID`. The operator wants each step to run as a user other than the user of the launcher. Then a process of a step cannot read the files of the launcher, and it cannot signal the launcher.

ADR 134 decision 11 gives this rule, but no code on main applies it. Evidence (main at 03ca83c2b):

- `git grep -n 'StepUser' origin/main -- '*.go'` gives only the type and its methods, a package comment and one unit test: `pkg/launcher/credentials.go:45`, `:197`, `:219`, `:237`, `:248`, `pkg/launcher/launcher.go:16` and `pkg/launcher/launcher_test.go:382`. No production code calls `StepUser.Owner` or `StepUser.Isolated`.
- `git grep -n 'syscall.Credential' origin/main -- '*.go'` gives no output.
- (read only) `pkg/launcher/run/sysproc_linux.go:11` `sysProcAttr()` sets only `Setpgid` and `Pdeathsig`.
- (read only) `pkg/launcher/run/run.go:146` `prepareDirs` creates the checkout, the home and the temporary directory with mode 0700 and the owner of the launcher. A step user could not open them.
- (read only) `pkg/launcher/run/step.go:282` `killGroup` signals the group with `syscall.Kill` as the launcher user. It only logs a warning on an error. With a separate step user and no `CAP_KILL`, this call gets `EPERM`.
- `git grep -n -E 'step-uid|StepUID|stepUser' origin/main -- '*.go'` gives no output. No flag, assignment field or setting carries the user ID of a step today.

The change `launcher-namespace-sweep` gates its part 2 (the sweep helper and the group kill of a separate step user) on this change (its task 0.3).

The user path this change must make work:

1. **Coordinator.** The operator configures the step user for the pool on a Firecracker or gVisor place. The coordinator starts `dustpan-launcher run` with `--step-uid` and `--step-gid` (Q1). No Firecracker or gVisor coordinator code on main sets these flags. The follow-up change `launcher-coordinator-step-user` does it.
2. **Launcher start.** The launcher checks the step user before the session exchange. It logs one line with the effective step user, or with the reason that the steps run as the launcher user.
3. **Directories.** Before the session exchange, a short-lived child process with the step credential creates the checkout, the home and the temporary directory. So the step user owns them. The launcher checks that the memory volume directory has mode 0711. It creates the step root there, with a 128-bit random name and mode 1733.
4. **Each step directory.** Before each step, the child creates the directory of the step in the step root. After the step, the child removes it, with the helper socket of `launcher-helper-socket` in it. At the end of the phase, the launcher removes the empty step root.
5. **Each step.** A child checks the step `dir` in the checkout. The launcher starts the step with a `Credential` of the step user. At every kill of the group, a child process with the step credential signals the process group.
6. **API.** The step record shows the user ID and the group ID that the step ran as (`curl` command in the guide).
7. **Docs.** The NEW guide `docs/guides/runner-step-user.md` tells the operator how to configure each place.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Step user is UID 0 or GID 0. | The launcher ends with `ExitUsage` before the session exchange and logs `the step user must not be user 0 or group 0.` | `dustpan-launcher run --help` |
| Step user is the user of the launcher. | The launcher ends with `ExitUsage` and logs `the step user must not be the user of the launcher (<uid>).` | `id -u` in the image |
| Step group is the group of the launcher. | The launcher ends with `ExitUsage` and logs `the step group must not be the group of the launcher (<gid>).` | `id -g` in the image |
| The capability sets of the launcher break the rule of `runner.CheckLauncherCapabilities`. | The launcher ends with `ExitSandbox` and logs the reason, for example `capability CAP_SETUID is missing from the effective set.` | `grep Cap /proc/self/status` in the image |
| `--secrets-dir` is longer than 55 bytes. | The launcher ends with `ExitUsage` before the session exchange. | `dustpan-launcher run --help` |
| With a step user, `--secrets-dir` does not have mode 0711. | The launcher ends with `ExitSandbox` before the session exchange. | `ls -ld <path>` |
| The step user cannot search and write the work directory. | The launcher ends with `ExitSandbox` and logs `the step user <uid> cannot reach the work directory <path>.` | `ls -ld <path>` |
| The checkout, the home or the temporary directory exists already, or has the wrong owner or mode after its creation. | The launcher ends with `ExitSandbox` before the session exchange and sends no step end. It logs `the directory <name> of the step user cannot be created: <reason>.` | `ls -ld <path>` |
| The group kill of a step fails. | The step and the phase fail. The step end gives the reason `the launcher could not signal the process group of the step: <error>.` | `curl` of the job, in the guide |

## What Changes

- The launcher gets the step user from the flags `--step-uid` and `--step-gid` of `run`, which the coordinator sets (Q1). With no step user, the steps run as the launcher user, as today, and the launcher logs that.
- The launcher checks the step user at its start, before the session exchange: not 0, not the launcher user and not the launcher group. A failed check ends the launcher with `ExitUsage` or `ExitSandbox` (Q8). No new exit code.
- One capability rule in `run` mode, in the NEW file `pkg/runner/capability.go` of this change (R2 B6, B7). The rule applies only with a step user: permitted and effective are exactly `CAP_SETUID` and `CAP_SETGID`, ambient is empty and `NoNewPrivs` is 1. With no step user, this change does not drop, read or check the capability sets. The drop with `capset` and the empty-set rule for a launcher with no step user are in the separate change `launcher-no-step-user-capability-drop` (lead, 2026-12-07). The bounding set is not checked.
- `runner.StepUser` is defined in the NEW file `pkg/runner/stepuser.go`. `pkg/launcher` uses it (R2 note 3).
- Least privilege (B1, lead, 2026-12-06). The launcher keeps only `CAP_SETUID` and `CAP_SETGID`. Each action as the step user runs in a short-lived child process with the step credential.
- The child is a NEW mode of the launcher binary, `dustpan-step-child`. It follows the model of the sweep helper of `launcher-namespace-sweep` part 2, but it is its own mode.
- Until the kill path of task 3.8 exists, the launcher refuses each step user with `ExitSandbox` (B2, lead, 2026-12-06).
- An unexported type `stepIdentity` in `pkg/launcher/run` holds the checked step user. Only its constructor makes a value. The phase run holds no other user or group.
- `command` sets `SysProcAttr.Credential` from `stepIdentity`, with no supplementary groups (Q3).
- `launcher.StepUser.Isolated` is removed. `launcher.StepUser.Owner` takes no argument and has no fallback to the launcher user (note 2).
- For a session with a step user, the step end carries the user ID and the group ID of the step (`runAs`). For a session with no step user, it carries no `runAs` (lead, 2026-12-06). The server stores them on the step record and shows them in the job API (Q7).
- The session request carries the step user, or none. The server stores it with the session. It writes one audit entry `runner.phase.step-user` for each phase that runs steps as a step user (Q7).
- A refused `stepUser` gives the audit entry `runner.session.refused` with a fixed reason (Q7, B6).
- The proxy session exchange refuses each `stepUser` with its own reason (B5).
- A step root on the memory volume, next to the secrets directory, with a 128-bit random name, mode 1733 and the launcher as owner. With a step user, the memory volume directory must have mode 0711. In the step root, each step gets the directory `s-<index>` with mode 0700. The child of the step user creates it and removes it with `os.Root.RemoveAll`. A failed removal starts no later step (R2 B1, R3 call 3).
- The child grammar for `launcher-helper-socket`: `mkdir <s-dir> profile`, `write <s-dir> profile <file name>` and `bind <s-dir> helper.sock`. The child sends the socket to the launcher with `SCM_RIGHTS`, and the launcher checks it (R3 calls 1 and 2).
- Every kill of a step group goes through the child with a step user. `ESRCH` is success. A failure ends the launcher with `ExitSandbox` (R2 B3).
- The check of the step `dir` runs in the child with a step user (R2 B5).
- The guide and the coordinators set a step user only in Firecracker and gVisor (Q2, Q6).
- The NEW guide `docs/guides/runner-step-user.md`, an update of `docs/reference/runner-api.md`, and an e2e step.

Not in this change:

- The profile credential files, the helper socket server and the peer UID check of the socket. No code on main writes them (`git grep -n -E 'net.Listen\("unix"|PulumiCredentials\(' origin/main -- pkg/launcher/run` gives no output). They belong to the separate change `launcher-helper-socket`, which comes after this change. That change puts them in the directory of each step of this change, on tmpfs (Q5).
- A step user on Kubernetes. ADR 136 decision 2 does not change (Q2).
- A step user in the `process` sandbox (Q6).
- The sweep helper. It is part 2 of `launcher-namespace-sweep`.
- Credential files in `s-<index>` before the sweep of `launcher-namespace-sweep` part 2 is on main. The steps of one phase share the step UID, so the sweep is the guard (R2 B4).
- One UID for each step. It is a known limit.
- The code of the Firecracker and gVisor coordinators that passes `--step-uid` and `--step-gid`. No change in `openspec/changes` owns these coordinators. The NEW follow-up change `launcher-coordinator-step-user` does it (lead, 2026-12-06).

## Depends on

- `130-138-launcher-steps-execution` (the step records and the step end).
- Part 1 of `launcher-namespace-sweep`, for its task 2.18: the single reaper that tasks 2.9, 2.20 and 3.8 use. Until that task is on main, main has no reaper, and the kill path of this change has nothing to call.
- Part 2 of `launcher-namespace-sweep` and the change `launcher-helper-socket` depend on this change.
- Follow-up dependency (lead, 2026-12-06): the coordinator part of `launcher-coordinator-step-user` makes the Firecracker and gVisor coordinators pass `--step-uid` and `--step-gid`. It depends on the kill path of this change (task 3.8) on main (B2). Until it lands, no step runs as a step user in production (task 5.1).

## Usability

- The launcher logs the effective step user at each start, also when it is the launcher user. No default is hidden.
- Each refusal names the value, the reason and one command.
- The guide says that a step user works in Firecracker and gVisor only. On Kubernetes and in the `process` sandbox, the steps run as the launcher user (Q2, Q6).
- The job API shows `runAs` as `null` for a step with no record of its user, never as `0:0` (note 8).

## ADR check

Quotes are from `docs/adr/` on main at 03ca83c2b. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 134: The launcher contract.** Changed by: ADR 199 (decisions 4 and 6), ADR 330 (decision 6), ADR 414 (decisions 2, 5, 9, 11). Current rule: "this ADR, with ADR 199, 330, 414". The ADR says "The project owner approved every decision of this ADR", and the label "(owner)" marks decisions 1, 5, 7 and 9.

- Decision 11 (not labeled owner): "Where the place allows it, each step runs as a user ID other than the user of the launcher (`launcher.StepUser`): in a Firecracker microVM, in a gVisor container, and in a pod whose security context gives the launcher `CAP_SETUID` and `CAP_SETGID`. The default pod of ADR 136 drops all capabilities, so its steps run as the user of the launcher." This change implements it. No conflict.
- Decision 11: "With a separate step user, the launcher creates the directory of each step, its credential files, the helper socket and the checkout, and gives them to the step user and its group (`launcher.StepUser.Owner`) before it writes a credential." This change does it for the checkout, the home, the temporary directory and the directory of each step. The child of the launcher creates them as the step user, so the step user owns them. `launcher.StepUser.Owner` stays and names that owner. This change also defines the child operations for the profile files and the helper socket. `launcher-helper-socket` calls them, in the directory of each step. The child binds the socket with mode 0600 (`launcher.ModeSocket`), as the step user. No conflict.
- Decision 11: "The launcher answers on the socket only a peer whose user ID, from the credentials of the socket, is the step user." Out of scope. The change `launcher-helper-socket` does it (Q5).
- Decision 3 (not labeled owner): "`dustpan-launcher run --server <URL> --handoff kubernetes|stdin|vsock|pipe`" and "A flag that is unknown, twice or without a value ends the launcher with the exit code 64. No flag carries a credential." This change extends decision 3 with the flags `--step-uid` and `--step-gid` (lead, 2026-12-06). A user ID is not a credential. A flag twice or without a value still ends with `ExitUsage`. Decision 3 has no owner tag, so the lead decides. No conflict.
- Decision 4.2: "create in it a new directory with mode 0700 that the user of the launcher owns ... The launcher writes credentials only in the new directory." The secrets directory stays with the launcher user. No conflict.
- Decision 5 (owner): "Each step runs in its own process group, with `PR_SET_NO_NEW_PRIVS`." `PR_SET_NO_NEW_PRIVS` blocks a gain of privilege through `execve`. It does not block a `setuid` call of a process with `CAP_SETUID`. The child sets it too. No conflict.
- Decision 9 (owner): at a timeout, the launcher sends "`SIGINT` to the process group of the step", then "`SIGKILL` to the group". With a step user, the child sends these signals as the step user. The signals and the times do not change. No conflict.

**ADR 136: The Kubernetes coordinator.** Changed by: ADR 139 (decision 9), ADR 305. Current rule: "this ADR, with ADR 139, 305". Decision 2 (not labeled owner): "`runAsNonRoot`, `allowPrivilegeEscalation: false`, all capabilities dropped and the `RuntimeDefault` seccomp profile." A pod with a step user needs `CAP_SETUID` and `CAP_SETGID`. With `runAsNonRoot`, the kernel may not give an added capability to the effective set of a non-root process. This change does not change decision 2 (lead, 2026-12-06). The Kubernetes coordinator sets no step user, so its pod keeps all capabilities dropped. No conflict. If the kind spike shows that a step user on Kubernetes needs a change to decision 2, that change goes to the owner (task 0.4).

**ADR 137: The machine coordinator.** Changed by: ADR 139 (decision 4), ADR 330 (decision 6). Decision 2 (owner): "`process`: a child process in its own Linux namespaces (user, mount, PID, ...)". A second user ID in a user namespace needs a mapping of more than one ID. This change sets no step user in `process` (Q6). Task 2.14 tests it. No conflict.

**ADR 250: Defense in depth for security code** (owner). Changed by: ADR 382 (decision 3), ADR 396 (decision 5). Decision 3: "Fail closed and record: an unknown value, a parse error, missing configuration or a dependency error means deny. Every denial and every use of a privilege goes to the audit log." The checks of this change fail closed. A failed group kill fails the step with a record. A refused `stepUser` writes `runner.session.refused` with its reason. The `runAs` field of each step and one audit entry `runner.phase.step-user` for each phase record the use of `CAP_SETUID` (Q7).

**ADR 414: The launcher sweeps the processes of a step, with no cgroup.** Not changed by another ADR. "The launcher starts it with the `CAP_SETUID` and `CAP_SETGID` that ADR 134 decision 11 already needs." Also: "The launcher gets no `CAP_KILL`, and the pod keeps its capability set." This change keeps the same two capabilities and adds no `CAP_KILL` (B1). No conflict.

rg used: `rg -l -i 'step user|StepUser|CAP_SETUID' docs/adr` gives `0134-the-launcher-contract.md` and `0414-the-launcher-sweeps-the-processes-of-a-step-with-no-cgroup.md`. `rg -l -i 'CAP_CHOWN|CAP_KILL|CAP_DAC|CAP_FOWNER' docs/adr` gives only 0414. `rg -l -i 'all capabilities|runAsNonRoot' docs/adr` adds 0136 and 0246 (the server chart, not the runner). `rg -l 'Firecracker' docs/adr` adds 0130, 0133 and 0137; 0137 holds the sandbox decision. ADR 250 applies to all security code.

## Open questions

Open questions: none. The lead answered Q1 to Q8 and the review items B1 to B8 on 2026-12-06. Each answer is below, with the question it closes.

- **Q1. The source of the user ID and the group ID.** Answer (lead, 2026-12-06): the flags `--step-uid <n>` and `--step-gid <n>` of `run`. The coordinator sets them. The coordinator knows the place and its capabilities, and the server does not. This extends ADR 134 decision 3, which has no owner tag.
- **Q2. Kubernetes.** Answer (lead, 2026-12-06): a step user only in Firecracker and gVisor, after a spike in kind. ADR 136 decision 2 does not change. If the spike shows that Kubernetes needs a change to ADR 136 decision 2, the implementer stops and reports (task 0.4). That change goes to the owner.
- **Q3. Supplementary groups.** Answer (lead, 2026-12-06): clear them. `Groups` is empty and `NoSetGroups` is false, so the start of the step clears them.
- **Q4. The owner of the home and the temporary directory.** Answer (lead, 2026-12-06): the step user and its group, with mode 0700, as the checkout.
- **Q5. Which change writes the credential files, the helper socket and the peer check.** Answer (lead, 2026-12-06): the separate change `launcher-helper-socket`. It holds the profile credential files, the helper socket server and the peer UID check. It puts them in the directory of each step of this change, which the child of the step user creates (lead, 2026-12-06). It comes after this change.
- **Q6. The `process` sandbox.** Answer (lead, 2026-12-06): no step user in `process` for now. The guide says so.
- **Q7. The record of the privilege use.** Answer (lead, 2026-12-06): the `runAs` field of each step, plus one audit entry for each phase. The server writes `runner.phase.step-user` at the session exchange of a phase that names a step user. A refused `stepUser` writes `runner.session.refused` with a fixed reason. The upload check uses this action too. The other refusals of the exchange keep the handoff refusal events (`runner.handoff-refused`). The existing reasons of the upload check stay the same.
- **Q8. The refused values and the exit codes.** Answer (lead, 2026-12-06): refuse UID 0, GID 0, the launcher UID and the launcher GID with `ExitUsage`. A refused capability set, or a work directory that the step user cannot reach, ends the launcher with `ExitSandbox`. No new exit code. A step GID other than the launcher GID keeps the files of the launcher group closed to a step.
- **B1. The capability model.** Answer (lead, 2026-12-06): least privilege. No `CAP_CHOWN`, `CAP_FOWNER`, `CAP_KILL` or DAC capability. A child with the step credential does each action as the step user. A failed group kill fails the step closed with a record.
- **B2. The order.** Answer (lead, 2026-12-06): until the kill path exists, the launcher refuses a step user with `ExitSandbox`. `launcher-coordinator-step-user` depends on the kill path.
- **B6 and B7. The grammar of `stepUser`.** Answer (lead, 2026-12-06): an allowlist with a fixed reason for each class. The largest value is 4294967294 at each layer, because the kernel reads 4294967295 as "no change".
- **R2 B1. The step root.** Answer (lead, 2026-12-06): mode 1733, owned by the launcher. The child creates `s-<index>` with `mkdirat` and removes it with `os.Root.RemoveAll`. `EEXIST` stays a refusal. The launcher removes the empty root at the end (design decision 9).
- **R2 B2. The socket.** Replaced by R3 call 1.
- **R2 B3. The kill sites.** Answer (lead, 2026-12-06): every kill site goes through the child with a step user. `ESRCH` is success. A failure fails closed with `ExitSandbox` (design decision 14).
- **R2 B4. The threat model.** Answer (lead, 2026-12-06): the steps of one phase share the step UID. The sweep is the guard. Credential files go into `s-<index>` only when the sweep is on main. One UID for each step is a known limit (design decision 21).
- **R2 B5. The step `dir`.** Answer (lead, 2026-12-06): the check runs in the child as the read operation (design decision 22).
- **R2 B6 and B7. The capability rule.** Answer (lead, 2026-12-06): `pkg/runner/capability.go` is in this change. One rule in `run` mode, with no check of the bounding set (design decision 19).
- **R2 B8. The `CheckStepUser` maximum.** Answer (lead, 2026-12-06): 4294967294. `CheckStepUser` is in `launcher-coordinator-step-user`, so this change has no row for it.
- **R2 notes.** A failed timeout or cancel kill ends with `ExitSandbox`. `setpgid` and `setsid` are a known limit that the sweep closes. `runner.StepUser` is in `pkg/runner`. With no step user in the session, the server accepts any `runAs` from 0 to 4294967294 (replaced by the lead on 2026-12-06: with no step user, the server refuses a `runAs`, and the launcher sends none). A second launcher in the same work directory is not supported.
- **R3 call 1. The socket.** Answer (lead, 2026-12-06): the socket is in `s-<index>`. A child binds it with mode 0600 and sends it with `SCM_RIGHTS`. The launcher checks the descriptor. `--secrets-dir` has at most 55 bytes (design decision 20).
- **R3 call 2. The child grammar.** Answer (lead, 2026-12-06): this change owns `mkdir <s-dir> profile`, `write <s-dir> profile <file name>` and `bind <s-dir> helper.sock` (design decision 6).
- **R3 call 3. The step root name.** Answer (lead, 2026-12-06): 128 random bits in base32, and the memory volume directory with mode 0711 (design decisions 9 and 10).

Considered and answered:

- Does `PR_SET_NO_NEW_PRIVS` block the `setuid` of the start? No. It blocks a gain through `execve` only (Linux `prctl(2)`).
- Does the step keep a capability after the start? No. A change from UID 0 or from a capable UID to a non-zero UID clears the permitted and effective sets, with no `SECBIT_KEEP_CAPS` (Linux `capabilities(7)`). Task 4.1 covers the capability drop.
- Does an absent step user change the behavior of today? No. It runs the steps as the launcher user, with a log line.
- Why not reuse the sweep helper? Part 2 of `launcher-namespace-sweep` waits for this change (its task 0.3), and its helper reads only `/proc`. This change needs writes and reads as the step user, and a kill path before part 2 exists.

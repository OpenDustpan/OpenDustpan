---
version: 1
---

## Why

**Persona: runner operator.** A runner operator runs jobs in a Firecracker microVM or a gVisor container. Some run them in a pod that gives the launcher `CAP_SETUID` and `CAP_SETGID`. The operator wants each step to run as a user other than the user of the launcher. Then a process of a step cannot read the files of the launcher, and it cannot signal the launcher.

ADR 134 decision 11 gives this rule, but no code on main applies it. Evidence (main at 03ca83c2b):

- `git grep -n 'StepUser' origin/main -- '*.go'` gives only the type and its methods, a package comment and one unit test: `pkg/launcher/credentials.go:45`, `:197`, `:219`, `:237`, `:248`, `pkg/launcher/launcher.go:16` and `pkg/launcher/launcher_test.go:382`. No production code calls `StepUser.Owner` or `StepUser.Isolated`.
- `git grep -n 'syscall.Credential' origin/main -- '*.go'` gives no output.
- (read only) `pkg/launcher/run/sysproc_linux.go:11` `sysProcAttr()` sets only `Setpgid` and `Pdeathsig`.
- (read only) `pkg/launcher/run/run.go:146` `prepareDirs` creates the checkout, the home and the temporary directory with mode 0700 and the owner of the launcher. A step user could not open them.
- `git grep -n -E 'step-uid|StepUID|stepUser' origin/main -- '*.go'` gives no output. No flag, assignment field or setting carries the user ID of a step today.

The change `launcher-namespace-sweep` gates its part 2 (the sweep helper and the group kill of a separate step user) on this change (its task 0.3).

The user path this change must make work:

1. **Coordinator.** The operator configures the step user for the pool or the place (the source is open question Q1). The coordinator starts the launcher with it.
2. **Launcher start.** The launcher checks the step user before the handoff. It logs one line with the effective step user, or with the reason that the steps run as the launcher user.
3. **Each step.** The launcher creates the directories of the step with the step user as owner. Then it starts the step with a `Credential` of that user and group.
4. **API.** The step record shows the user ID and the group ID that the step ran as (`curl` command in the guide).
5. **Docs.** The NEW guide `docs/guides/runner-step-user.md` tells the operator how to configure each place.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Step user is UID 0 or GID 0. | The launcher ends with exit code 64 before the handoff and logs `the step user must not be user 0 or group 0.` | `dustpan-launcher run --help` |
| Step user is the user of the launcher. | The launcher ends with exit code 64 and logs `the step user must not be the user of the launcher (<uid>).` | `id -u` in the image |
| Step user set, but the launcher has no `CAP_SETUID` or `CAP_SETGID`. | The launcher ends with exit code 67 and logs `the launcher cannot run steps as user <uid>: capability <name> is missing.` | `grep Cap /proc/self/status` in the image |
| The work directory is not searchable by the step user. | The launcher ends with exit code 67 and logs `the step user <uid> cannot reach the work directory <path>.` | `ls -ld <path>` |
| A step directory has the wrong owner after its creation. | The step does not start. The step end gives the reason `the step directory has owner <uid>, not the step user <uid>.` | `curl` of the job, in the guide |

## What Changes

- The launcher gets the step user from one source (Q1). With no step user, the steps run as the launcher user, as today, and the launcher logs that.
- The launcher checks the step user at its start: not 0, not the launcher user, and the launcher has `CAP_SETUID` and `CAP_SETGID`. A failed check ends the launcher before the handoff.
- An unexported type `stepIdentity` in `pkg/launcher/run` holds the checked step user. Only its constructor makes a value. The phase run holds no other user or group.
- `command` sets `SysProcAttr.Credential` from `stepIdentity`, with no supplementary groups (Q3).
- `prepareDirs` and the step directory code create each directory and set its owner from `stepIdentity` with `fchown`. Then they check the owner and the mode with `fstat`.
- The step end carries the user ID and the group ID of the step (`runAs`). The server stores them on the step record and shows them in the job API.
- The NEW guide `docs/guides/runner-step-user.md` and an e2e step.

Not in this change:

- The credential files and the helper socket. No code on main writes them (`git grep -n -E 'net.Listen\("unix"|PulumiCredentials\(' origin/main -- pkg/launcher/run` gives no output). The change that writes them must create them through `stepIdentity` (Q5).
- The peer user check of the helper socket (Q5).
- The sweep helper. It is part 2 of `launcher-namespace-sweep`.

## Depends on

- `130-138-launcher-steps-execution` (the step records and the step end).
- Nothing else. Part 2 of `launcher-namespace-sweep` depends on this change.

## Usability

- The launcher logs the effective step user at each start, also when it is the launcher user. No default is hidden.
- Each refusal names the value, the reason and one command.
- A gap: an operator on Kubernetes may find that a pod with `runAsNonRoot` cannot give the launcher effective capabilities (Q2). The guide must say what works, after the lead decides Q2.

## ADR check

Quotes are from `docs/adr/` on main at 03ca83c2b. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 134: The launcher contract.** Changed by: ADR 199 (decisions 4 and 6), ADR 330 (decision 6), ADR 414 (decisions 2, 5, 9, 11). Current rule: "this ADR, with ADR 199, 330, 414". The ADR says "The project owner approved every decision of this ADR", and the label "(owner)" marks decisions 1, 5, 7 and 9.

- Decision 11 (not labeled owner): "Where the place allows it, each step runs as a user ID other than the user of the launcher (`launcher.StepUser`): in a Firecracker microVM, in a gVisor container, and in a pod whose security context gives the launcher `CAP_SETUID` and `CAP_SETGID`. The default pod of ADR 136 drops all capabilities, so its steps run as the user of the launcher." This change implements it. No conflict.
- Decision 11: "With a separate step user, the launcher creates the directory of each step, its credential files, the helper socket and the checkout, and gives them to the step user and its group (`launcher.StepUser.Owner`) before it writes a credential." This change does it for the step directory and the checkout. It names no owner for the home and the temporary directory (Q4).
- Decision 11: "The launcher answers on the socket only a peer whose user ID, from the credentials of the socket, is the step user." Out of scope (Q5).
- Decision 3 (not labeled owner): "No flag carries a credential." A user ID is not a credential. A new flag extends decision 3 (Q1).
- Decision 4.2: "create in it a new directory with mode 0700 that the user of the launcher owns ... The launcher writes credentials only in the new directory." The secrets directory stays with the launcher user. No conflict.
- Decision 5 (owner): "Each step runs in its own process group, with `PR_SET_NO_NEW_PRIVS`." `PR_SET_NO_NEW_PRIVS` blocks a gain of privilege through `execve`. It does not block a `setuid` call of a process with `CAP_SETUID`. No conflict.

**ADR 136: The Kubernetes coordinator.** Changed by: ADR 139 (decision 9), ADR 305. Current rule: "this ADR, with ADR 139, 305". Decision 2 (not labeled owner): "`runAsNonRoot`, `allowPrivilegeEscalation: false`, all capabilities dropped and the `RuntimeDefault` seccomp profile." A pod with a step user needs `CAP_SETUID` and `CAP_SETGID`. With `runAsNonRoot`, the kernel may not give an added capability to the effective set of a non-root process. Possible conflict (Q2).

**ADR 137: The machine coordinator.** Changed by: ADR 139 (decision 4), ADR 330 (decision 6). Decision 2 (owner): "`process`: a child process in its own Linux namespaces (user, mount, PID, ...)". A second user ID in a user namespace needs a mapping of more than one ID (Q6).

**ADR 250: Defense in depth for security code** (owner). Changed by: ADR 382 (decision 3), ADR 396 (decision 5). Decision 3: "Fail closed and record: an unknown value, a parse error, missing configuration or a dependency error means deny. Every denial and every use of a privilege goes to the audit log." The checks of this change fail closed. The record of each use of `CAP_SETUID` is Q7.

**ADR 414: The launcher sweeps the processes of a step, with no cgroup.** Not changed by another ADR. "The launcher starts it with the `CAP_SETUID` and `CAP_SETGID` that ADR 134 decision 11 already needs." No conflict: this change gives the step user that the helper uses.

rg used: `rg -l -i 'step user|StepUser|CAP_SETUID' docs/adr` gives `0134-the-launcher-contract.md` and `0414-the-launcher-sweeps-the-processes-of-a-step-with-no-cgroup.md`. `rg -l -i 'all capabilities|runAsNonRoot' docs/adr` adds 0136 and 0246 (the server chart, not the runner). `rg -l 'Firecracker' docs/adr` adds 0130, 0133 and 0137; 0137 holds the sandbox decision. ADR 250 applies to all security code.

## Open questions

These need a call. Each one is security semantics or a product choice that no ADR gives. The gate stays closed until each is answered.

- **Q1. The source of the user ID and the group ID.** Decides: the lead (a new flag extends ADR 134 decision 3). Options: (a) flags `--step-uid <n> --step-gid <n>` of `run`, which the coordinator sets. (b) A field of the assignment, from the pool settings on the server. (c) A fixed reserved ID when the launcher has the capabilities. Recommendation: (a). The coordinator knows the place and its capabilities. The server does not. Option (c) is an implicit rule.
- **Q2. Kubernetes.** Decides: the lead, the owner when ADR 136 decision 2 must change. With `runAsNonRoot`, an added `CAP_SETUID` may not reach the effective set of the launcher. Options: (a) a step user only in Firecracker and gVisor; (b) a pod template that runs the launcher as UID 0 with only `SETUID` and `SETGID`, which conflicts with `runAsNonRoot`. Recommendation: (a), and the guide says so. A spike in kind must confirm the kernel behavior first.
- **Q3. Supplementary groups.** Decides: the lead. Recommendation: none (`Groups` empty, `NoSetGroups` false, so the start clears them). Least privilege, ADR 250 decision 3.
- **Q4. The owner of the home and the temporary directory.** Decides: the lead. ADR 134 names the step directory, the credential files, the socket and the checkout only. Recommendation: the step user, with mode 0700, as the checkout. Else a tool cannot write its cache.
- **Q5. Which change writes the credential files, the helper socket and the peer check.** Decides: the PM. No open change on main covers them. `rg -l -i 'helper socket|SocketHelper' openspec/changes` on main gives no output.
- **Q6. The `process` sandbox.** Decides: the lead. A step user there needs a user namespace that maps two IDs. Recommendation: no step user in `process` for now; the guide says so.
- **Q7. The record of the privilege use.** Decides: the lead. ADR 250 says each use of a privilege goes to the audit log. Options: (a) the `runAs` field of the step record only; (b) also one audit entry for each phase that runs steps as a step user. Recommendation: (b), one entry for each phase, not for each step.
- **Q8. UID or GID equal to the launcher group, or a GID 0 with a non-zero UID.** Decides: the lead. Recommendation: refuse UID 0, GID 0 and the launcher UID. Allow the launcher GID only if the lead accepts the shared group read.

Considered and answered:

- Does `PR_SET_NO_NEW_PRIVS` block the `setuid` of the start? No. It blocks a gain through `execve` only (Linux `prctl(2)`).
- Does the step keep a capability after the start? No. A change from UID 0 or from a capable UID to a non-zero UID clears the permitted and effective sets, with no `SECBIT_KEEP_CAPS` (Linux `capabilities(7)`). Task 1.4 tests it.
- Does a zero `StepUser` change the behavior of today? No. It runs the steps as the launcher user, with a log line.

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

1. **Coordinator.** The operator configures the step user for the pool on a Firecracker or gVisor place. The coordinator starts `dustpan-launcher run` with `--step-uid` and `--step-gid` (Q1). No Firecracker or gVisor coordinator code on main sets these flags. The follow-up change `launcher-coordinator-step-user` does it.
2. **Launcher start.** The launcher checks the step user before the handoff. It logs one line with the effective step user, or with the reason that the steps run as the launcher user.
3. **Each step.** The launcher creates the directories of the step with the step user as owner. Then it starts the step with a `Credential` of that user and group.
4. **API.** The step record shows the user ID and the group ID that the step ran as (`curl` command in the guide).
5. **Docs.** The NEW guide `docs/guides/runner-step-user.md` tells the operator how to configure each place.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| Step user is UID 0 or GID 0. | The launcher ends with `ExitUsage` before the handoff and logs `the step user must not be user 0 or group 0.` | `dustpan-launcher run --help` |
| Step user is the user of the launcher. | The launcher ends with `ExitUsage` and logs `the step user must not be the user of the launcher (<uid>).` | `id -u` in the image |
| Step group is the group of the launcher. | The launcher ends with `ExitUsage` and logs `the step group must not be the group of the launcher (<gid>).` | `id -g` in the image |
| Step user set, but the launcher has no `CAP_SETUID` or `CAP_SETGID`. | The launcher ends with `ExitSandbox` and logs `the launcher cannot run steps as user <uid>: capability <name> is missing.` | `grep Cap /proc/self/status` in the image |
| The work directory is not searchable by the step user. | The launcher ends with `ExitSandbox` and logs `the step user <uid> cannot reach the work directory <path>.` | `ls -ld <path>` |
| A step directory has the wrong owner after its creation. | The step does not start. The step end gives the reason `the step directory has owner <uid>, not the step user <uid>.` | `curl` of the job, in the guide |

## What Changes

- The launcher gets the step user from the flags `--step-uid` and `--step-gid` of `run`, which the coordinator sets (Q1). With no step user, the steps run as the launcher user, as today, and the launcher logs that.
- The launcher checks the step user at its start: not 0, not the launcher user and not the launcher group. The launcher must have `CAP_SETUID` and `CAP_SETGID`. A failed check ends the launcher before the handoff, with `ExitUsage` or `ExitSandbox` (Q8). No new exit code.
- An unexported type `stepIdentity` in `pkg/launcher/run` holds the checked step user. Only its constructor makes a value. The phase run holds no other user or group.
- `command` sets `SysProcAttr.Credential` from `stepIdentity`, with no supplementary groups (Q3).
- `prepareDirs` and the step directory code create each directory and set its owner from `stepIdentity` with `fchown`. Then they check the owner and the mode with `fstat`.
- The step end carries the user ID and the group ID of the step (`runAs`). The server stores them on the step record and shows them in the job API (Q7).
- The session request carries the step user, or none. The server writes one audit entry `runner.phase.step-user` for each phase that runs steps as a step user (Q7). A refused `stepUser` gives the audit entry `runner.session.refused` with a reason (Q7).
- The guide and the coordinators set a step user only in Firecracker and gVisor (Q2, Q6).
- The NEW guide `docs/guides/runner-step-user.md` and an e2e step.

Not in this change:

- The profile credential files, the helper socket server and the peer UID check of the socket. No code on main writes them (`git grep -n -E 'net.Listen\("unix"|PulumiCredentials\(' origin/main -- pkg/launcher/run` gives no output). They belong to the separate change `launcher-helper-socket`, which comes after this change. That change creates them through `stepIdentity` (Q5).
- A step user on Kubernetes. ADR 136 decision 2 does not change (Q2).
- A step user in the `process` sandbox (Q6).
- The sweep helper. It is part 2 of `launcher-namespace-sweep`.
- The code of the Firecracker and gVisor coordinators that passes `--step-uid` and `--step-gid`. No change in `openspec/changes` owns these coordinators. The NEW follow-up change `launcher-coordinator-step-user` does it (lead, 2026-12-06).

## Depends on

- `130-138-launcher-steps-execution` (the step records and the step end).
- Nothing else. Part 2 of `launcher-namespace-sweep` and the change `launcher-helper-socket` depend on this change.
- Follow-up dependency (lead, 2026-12-06): the NEW change `launcher-coordinator-step-user`. It makes the Firecracker and gVisor coordinators pass `--step-uid` and `--step-gid`. It depends on this change. Until it lands, no step runs as a step user in production (task 4.1).

## Usability

- The launcher logs the effective step user at each start, also when it is the launcher user. No default is hidden.
- Each refusal names the value, the reason and one command.
- The guide says that a step user works in Firecracker and gVisor only. On Kubernetes and in the `process` sandbox, the steps run as the launcher user (Q2, Q6).

## ADR check

Quotes are from `docs/adr/` on main at 03ca83c2b. "Current rule" is from `docs/adr/INDEX.md`.

**ADR 134: The launcher contract.** Changed by: ADR 199 (decisions 4 and 6), ADR 330 (decision 6), ADR 414 (decisions 2, 5, 9, 11). Current rule: "this ADR, with ADR 199, 330, 414". The ADR says "The project owner approved every decision of this ADR", and the label "(owner)" marks decisions 1, 5, 7 and 9.

- Decision 11 (not labeled owner): "Where the place allows it, each step runs as a user ID other than the user of the launcher (`launcher.StepUser`): in a Firecracker microVM, in a gVisor container, and in a pod whose security context gives the launcher `CAP_SETUID` and `CAP_SETGID`. The default pod of ADR 136 drops all capabilities, so its steps run as the user of the launcher." This change implements it. No conflict.
- Decision 11: "With a separate step user, the launcher creates the directory of each step, its credential files, the helper socket and the checkout, and gives them to the step user and its group (`launcher.StepUser.Owner`) before it writes a credential." This change does it for the step directory and the checkout. It names no owner for the home and the temporary directory (Q4).
- Decision 11: "The launcher answers on the socket only a peer whose user ID, from the credentials of the socket, is the step user." Out of scope. The change `launcher-helper-socket` does it (Q5).
- Decision 3 (not labeled owner): "`dustpan-launcher run --server <URL> --handoff kubernetes|stdin|vsock|pipe`" and "A flag that is unknown, twice or without a value ends the launcher with the exit code 64. No flag carries a credential." This change extends decision 3 with the flags `--step-uid` and `--step-gid` (lead, 2026-12-06). A user ID is not a credential. A flag twice or without a value still ends with `ExitUsage`. Decision 3 has no owner tag, so the lead decides. No conflict.
- Decision 4.2: "create in it a new directory with mode 0700 that the user of the launcher owns ... The launcher writes credentials only in the new directory." The secrets directory stays with the launcher user. No conflict.
- Decision 5 (owner): "Each step runs in its own process group, with `PR_SET_NO_NEW_PRIVS`." `PR_SET_NO_NEW_PRIVS` blocks a gain of privilege through `execve`. It does not block a `setuid` call of a process with `CAP_SETUID`. No conflict.

**ADR 136: The Kubernetes coordinator.** Changed by: ADR 139 (decision 9), ADR 305. Current rule: "this ADR, with ADR 139, 305". Decision 2 (not labeled owner): "`runAsNonRoot`, `allowPrivilegeEscalation: false`, all capabilities dropped and the `RuntimeDefault` seccomp profile." A pod with a step user needs `CAP_SETUID` and `CAP_SETGID`. With `runAsNonRoot`, the kernel may not give an added capability to the effective set of a non-root process. This change does not change decision 2 (lead, 2026-12-06). The Kubernetes coordinator sets no step user, so its pod keeps all capabilities dropped. No conflict. If the kind spike shows that a step user on Kubernetes needs a change to decision 2, that change goes to the owner (task 0.4).

**ADR 137: The machine coordinator.** Changed by: ADR 139 (decision 4), ADR 330 (decision 6). Decision 2 (owner): "`process`: a child process in its own Linux namespaces (user, mount, PID, ...)". A second user ID in a user namespace needs a mapping of more than one ID. This change sets no step user in `process` (Q6). No conflict.

**ADR 250: Defense in depth for security code** (owner). Changed by: ADR 382 (decision 3), ADR 396 (decision 5). Decision 3: "Fail closed and record: an unknown value, a parse error, missing configuration or a dependency error means deny. Every denial and every use of a privilege goes to the audit log." The checks of this change fail closed. A refused `stepUser` writes `runner.session.refused` with its reason. The `runAs` field of each step and one audit entry `runner.phase.step-user` for each phase record the use of `CAP_SETUID` (Q7).

**ADR 414: The launcher sweeps the processes of a step, with no cgroup.** Not changed by another ADR. "The launcher starts it with the `CAP_SETUID` and `CAP_SETGID` that ADR 134 decision 11 already needs." No conflict: this change gives the step user that the helper uses.

rg used: `rg -l -i 'step user|StepUser|CAP_SETUID' docs/adr` gives `0134-the-launcher-contract.md` and `0414-the-launcher-sweeps-the-processes-of-a-step-with-no-cgroup.md`. `rg -l -i 'all capabilities|runAsNonRoot' docs/adr` adds 0136 and 0246 (the server chart, not the runner). `rg -l 'Firecracker' docs/adr` adds 0130, 0133 and 0137; 0137 holds the sandbox decision. ADR 250 applies to all security code.

## Open questions

Open questions: none. The lead answered Q1 to Q8 on 2026-12-06. Each answer is below, with the question it closes.

- **Q1. The source of the user ID and the group ID.** Answer (lead, 2026-12-06): the flags `--step-uid <n>` and `--step-gid <n>` of `run`. The coordinator sets them. The coordinator knows the place and its capabilities, and the server does not. This extends ADR 134 decision 3, which has no owner tag.
- **Q2. Kubernetes.** Answer (lead, 2026-12-06): a step user only in Firecracker and gVisor, after a spike in kind. ADR 136 decision 2 does not change. If the spike shows that Kubernetes needs a change to ADR 136 decision 2, the implementer stops and reports (task 0.4). That change goes to the owner.
- **Q3. Supplementary groups.** Answer (lead, 2026-12-06): clear them. `Groups` is empty and `NoSetGroups` is false, so the start of the step clears them.
- **Q4. The owner of the home and the temporary directory.** Answer (lead, 2026-12-06): the step user and its group, with mode 0700, as the checkout.
- **Q5. Which change writes the credential files, the helper socket and the peer check.** Answer (lead, 2026-12-06): the separate change `launcher-helper-socket`. It holds the profile credential files, the helper socket server and the peer UID check. It comes after this change. This change does not hold them.
- **Q6. The `process` sandbox.** Answer (lead, 2026-12-06): no step user in `process` for now. The guide says so.
- **Q7. The record of the privilege use.** Answer (lead, 2026-12-06): the `runAs` field of each step, plus one audit entry for each phase. The server writes `runner.phase.step-user` at the session exchange of a phase that names a step user. A refused session exchange writes `runner.session.refused` with a reason field, so one action covers all session refusals (lead, 2026-12-06). The new reasons are `step-user-invalid` (UID 0 or GID 0) and `step-user-range` (not a whole number from 0 to 2^32-1). The existing reasons of the upload check stay the same.
- **Q8. The refused values and the exit codes.** Answer (lead, 2026-12-06): refuse UID 0, GID 0, the launcher UID and the launcher GID (lead, 2026-12-06). An invalid step user ends the launcher with `ExitUsage`. A missing capability, or a work directory that the step user cannot reach, ends it with `ExitSandbox`. No new exit code. A step GID equal to the launcher GID ends the launcher with `ExitUsage` (lead, 2026-12-06). Then no file of the launcher group is open to a step.

Considered and answered:

- Does `PR_SET_NO_NEW_PRIVS` block the `setuid` of the start? No. It blocks a gain through `execve` only (Linux `prctl(2)`).
- Does the step keep a capability after the start? No. A change from UID 0 or from a capable UID to a non-zero UID clears the permitted and effective sets, with no `SECBIT_KEEP_CAPS` (Linux `capabilities(7)`). Task 1.4 tests it.
- Does a zero `StepUser` change the behavior of today? No. It runs the steps as the launcher user, with a log line.

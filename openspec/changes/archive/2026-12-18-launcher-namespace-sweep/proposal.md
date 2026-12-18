---
version: 6
---

Issue: #4844.

## Why

**Persona: runner operator.** A runner operator runs jobs on team hosts and in Kubernetes. They need each step to end with all of its processes, so that no process of one step runs into the next step or after the job.

Today the launcher ends a step with `SIGKILL` to the process group of the step. A process of the step can call `setsid()` or `setpgid()` and leave that group. Then the group kill misses it. The process can keep the output pipe open, read the helper socket during the next tool step, or run after the job.

The user path this change must make work:

1. **Runner.** The runner starts the launcher. In a container, the launcher is PID 1. On a host, under a runtime init or in a VM, it is not.
2. **Launcher.** At its start, the launcher selects its cleanup mode, writes it to its log, and writes it to the log of each step.
3. **Step end.** After each step ends, also after a timeout or a cancel, the launcher sweeps the processes that the step left. It writes one record for each process that it kills.
4. **API.** The step record of the jobs API shows the cleanup mode of the step (`cleanupMode`).
5. **Docs.** The NEW guide `docs/guides/step-process-cleanup.md` tells the operator what each mode removes and what can stay.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A process of a step stays after the sweep, for example a process of another user. | The launcher fails the phase with the message `step <name>: the process sweep left <n> processes`, and starts no next step. In mode `pid1` it then exits, so the kernel ends every process of the container. | `curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"` |
| The sweep hits its cap of rounds or time, for example because a step forks without a stop. | The launcher writes the record `the process sweep stopped at its cap of 64 rounds` or `the process sweep stopped at its cap of 5 seconds after <n> rounds`, fails the phase as above, and starts no next step. | `curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"` |
| On Linux, the launcher is not PID 1 and cannot set the child subreaper flag. | The launcher refuses the first step with the message `the launcher could not set the child subreaper flag: <error>`, writes a failure record, fails the phase and starts no step. | `curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"` |
| A launcher built for macOS. | The launcher log says `cleanup mode process-group: a process that leaves the process group of the step can stay`. The mode `run` then stops with exit code 67 before the first step. | `make build-launcher` (a Linux build) |
| After `launcher-step-user`: a step runs as a separate step user, and the launcher cannot start the sweep helper as that user. | The launcher fails the phase with the message `step <name>: the sweep helper did not end the processes of the step user: <error>`, and starts no next step. | `curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"` |
| The scan of `/proc` cannot see every process of the step, for example under a `hidepid` mount. | The launcher writes `the process sweep cannot see every process of the step: <check>.` with the reason `proc`, fails the phase, and starts no next step. | `grep proc /proc/self/mountinfo` (in the container of the launcher) |
| After `launcher-step-user`: the sweep helper does not end within the bound, for example because a process of the step user stopped it. | The launcher stops the wait, fails the phase with the reason `helper`, and starts no next step. In mode `pid1` it then exits, so the kernel ends the namespace. | `curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"` |
| A launcher sends a step end with no cleanup mode, with an unknown one, or with an unknown sweep failure. | The server answers 400 with code `invalid` and writes the audit entry `runner.step.end-refused`. | `make build-launcher` (a launcher of the same release as the server) |
| The launcher cannot signal the process group of a step with no step user, for example with `EPERM`. | The launcher fails the step and the phase with the message `the launcher could not signal the process group of the step`. The error goes to the log of the launcher. It starts no next step. | `curl -H "Authorization: Bearer $TOKEN" "$SERVER/api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}"` |
| An operator looks for the reason of a failed sweep. | The audit entry `runner.step.sweep-failed` holds the reason, the job and the step. | `curl -H "Authorization: token $DUSTPAN_ADMIN_TOKEN" "$SERVER/api/audit/entries?organization=acme&pageSize=50"` |

Evidence for the claims above:

- The launcher ends a step with a kill of its process group only. Proof: `rg -n 'syscall\.Kill\(' pkg/launcher cmd/dustpan-launcher -g '!*_test.go'` gives one line: `pkg/launcher/run/step.go:282: if err := syscall.Kill(-pid, sig); ...` (func killGroup).
- No code on main sets the child subreaper flag. Proof: `rg -n 'SUBREAPER|SubReaper|subreaper' --type go .` gives no output.
- Today the launcher has no helper process of its own. Proof: `rg -n 'exec\.Command|exec\.Cmd' pkg/launcher cmd/dustpan-launcher --type go -g '!*_test.go'` gives only `pkg/launcher/run/step.go:300`, `:321` and `pkg/launcher/run/command.go:23`, `:67`. All four are the command of a step. The credential helper socket and the job proxy are goroutines of the launcher process. This change adds one helper process: the sweep helper (part 2).
- The `kill(-1)` of the launcher misses a step that runs as a separate step user. kill(2): "the real or effective user ID of the sending process must equal the real or saved set-user-ID of the target process". The launcher has no `CAP_KILL`.
- The server writes no audit entry for an accepted step end. Proof: in `internal/api/runnerapi/session.go`, `func stepEnd` writes an audit entry only on a refusal (`recordEndRefusal`, `recordUnphasedEndRefusal`).
- The launcher does not read its own process ID. Proof: `rg -n 'Getpid\(\)' pkg/launcher cmd/dustpan-launcher` gives no output.
- No step runs as a separate step user on main. The type `launcher.StepUser` exists, but no production code uses it. Proof: `git grep -n 'StepUser' origin/main -- '*.go'` (main at `03ca83c2b`) gives only `pkg/launcher/credentials.go` (comments at :45 and :197, the type at :219, `Owner` at :237, `Isolated` at :248), a comment at `pkg/launcher/launcher.go:16`, and the test `pkg/launcher/launcher_test.go:382` (`TestStepUserIsolated`). `git grep -n 'syscall.Credential' origin/main -- '*.go'` gives no output. The step command gets `sysProcAttr()` (`pkg/launcher/run/command.go:69`), which sets only `Setpgid` and, on Linux, `Pdeathsig`. The branch of `130-138-launcher-steps-execution` adds no `Credential` either.

## What Changes

This change has two parts (lead, 2026-12-06):

- Part 1 builds now, after `130-138-launcher-steps-execution`. It is the sweep of mode `pid1` by the own `kill(-1)` of the launcher after the `getpid()` check, and mode `subreaper`. It also has the visibility check, the scan proof, the reap and the pidfd walk. It also has the step session (`Setsid`), the mode 0711 of `copy`, the records, the step end fields and the audit entry.
- Part 2 is gated: the sweep helper, the helper guards and the group kill of a separate step user. Each of its tasks says "Part 2: blocked by launcher-step-user". Task 0.3 stops them until the change `launcher-step-user` is on main. That change makes a step run as a separate step user. Before it, part 2 has no caller and no test that can run it. In the spec, the name of each part 2 requirement ends with "(part 2)".
- The change stays open after part 1 merges. Nobody archives it until `launcher-step-user` merges and the part 2 tasks are ticked (lead, 2026-12-06). Part 2 does not move to the change `launcher-step-user` (lead, 2026-12-06).

The changes. A bullet that starts with "Part 2" is gated by task 0.3:

- The launcher selects one cleanup mode at its start: `pid1` when its process ID is 1, else `subreaper` on Linux, else `process-group` on a platform with no subreaper (macOS). On Linux, a failed `prctl(PR_SET_CHILD_SUBREAPER, 1)` refuses the first step. There is no fallback on Linux (lead, 2026-12-05).
- In every mode, the process-group kill of the step runs first, as a layer (lead, 2026-12-05). Every kill site uses one path. The kill sites are end of step, timeout, cancel, stop signal, grace, end of context, lost claim and `checkStarted`. With no step user, the launcher sends it. An error other than `ESRCH` fails the step and the phase, not only a log line. The launcher never reaps the step process before the group kill. At a site where the step still runs, it kills the group directly, with no wait first. Only at the end-of-step site does it wait for the end of the step on a pidfd (`pidfd_open` and a blocking `epoll_wait`, which does not reap), kill the group, then reap (lead, 2026-12-06). Task 2.18 owns the single reaper.
- Mode `pid1`: after each step, the launcher checks that `getpid()` is 1, then sends `kill(-1, SIGKILL)`. It reaps and records each orphan, then scans `/proc` again. It repeats until the scan lists no process other than itself and its helpers (lead, 2026-12-05). In part 1, the only exemption is the launcher. Part 2 adds the sweep helper.
- Mode `subreaper`: after each step, the launcher walks `/proc`. It opens each child with `pidfd_open`, checks its start time, and signals it with `pidfd_send_signal`. It never calls `kill(-1)`. It reaps and records each orphan, then scans `/proc` again. It repeats until it has no child other than its helpers. In part 1, the only exemption is the launcher, so it repeats until it has no child. Part 2 adds the sweep helper. Escapees of the step are its children, because the kernel reparents an orphan to the nearest subreaper.
- Part 2. A separate step user: after its own kill, the launcher starts the sweep helper as the step user in each round. The helper is the launcher binary with the base name `dustpan-sweep-helper`. In mode `pid1`, it checks that its parent is process 1, then calls `kill(-1, SIGKILL)`. In mode `subreaper`, it walks `/proc` as the launcher does. The launcher gets no `CAP_KILL` (lead, 2026-12-05).
- Each step starts in its own step session (`Setsid`), so it is also the leader of its process group (lead, 2026-12-05). This extends ADR 134 decision 5. The stored session of a step (`StepState.Sid` of `130-138-launcher-steps-execution`) changes: it was the session of the launcher, and it is now the process ID of the step. `validateProcess` refuses a state file with a session other than the process ID. A state file of an earlier launcher then fails closed; no tag shipped one.
- Before each scan, the launcher proves that the scan can see the processes of the step. `/proc/self` is the launcher, and the mount has no `hidepid` and no `subset=pid`. Part 2 adds the check that the scan lists the running helper. `EACCES` means that the scan cannot see. A failure gives the reason `proc`.
- Part 2. The launcher waits for the sweep helper in a goroutine and stops at the bound, with the reason `helper`. In mode `pid1` it then exits. The helper starts from `/proc/self/exe`, with an empty environment and `Setsid`, and it sets `PR_SET_NO_NEW_PRIVS` and `PR_SET_DUMPABLE` 0. Its walk skips its own process ID. Each guard has its own requirement and test.
- Part 2. With a separate step user, every kill site goes only through `dustpan-step-child` of `launcher-step-user` (its decision 14 and task 3.8). The launcher sends no group signal itself, and the sweep helper has no group path (lead, 2026-12-06). With no step user, no child starts. Each wait stops at 5 seconds, with the reason `helper`.
- The sweep adds no capability, and the launcher gets no `CAP_KILL`. The capability rule is in launcher-step-user: run mode only; with a step user, permitted and effective are exactly CAP_SETUID and CAP_SETGID, ambient is empty and NoNewPrivs is 1; with no step user, all three sets are empty after capset and NoNewPrivs is 1; the bounding set is not checked. If this text and launcher-step-user differ, launcher-step-user is correct.
- The proof of a sweep is the new scan of `/proc`, never the return value of `kill(-1)`. A zombie that the launcher reaped is gone, so the scan does not count it.
- Mode `process-group`: the process-group kill that the launcher does today, with a record that a process that leaves the group can stay. This is the mode of a build for macOS. The mode `run` on macOS still stops with exit code 67 before the first step.
- Each sweep repeats until no process is left, with a cap of 64 rounds and 5 seconds. At the cap, or when a process stays, the launcher writes a record, fails the phase and starts no next step. The record names the bound that stopped the sweep: the rounds or the time.
- Each killed process gets one record with its process ID and its `comm` name only, never its environment or its command line.
- The launcher writes its mode to its log at the start, to the log of each step, and in the step end (NEW field `cleanupMode` of `protocol.StepEnd`). The server checks the value on an allowlist and stores it in the step record (NEW field `job.StepRecord.CleanupMode`). The jobs API shows it as `cleanupMode` of `JobStepRecord`.
- A failed sweep or a refused start goes into the step end as the reason (NEW field `sweepFailure` of `protocol.StepEnd`). The server checks it on an allowlist. It writes the audit entry `runner.step.sweep-failed` with outcome failure, and the entry stores the reason (lead, 2026-12-05).
- An e2e step proves that the end of the launcher as PID 1 ends every process of its namespace. The `pid1` tests run the launcher as PID 1 in a container with no privilege and all capabilities dropped. The unit tests cover mode `subreaper`.
- The `pid1` e2e steps run from a NEW test image, e2e/testdata/launcher-pid1/Dockerfile: `FROM scratch` with the static launcher and a static step helper (NEW package e2e/launcherpid1/stephelper). The build helper `buildLauncherPID1Image` builds the two binaries and the image. The steps have the build constraint `e2e && launcherpid1` and their own Makefile target, `make launcher-pid1-smoke`, as `make compose-smoke` has. `make e2e` and the gate of the driver do not run them. Inside the target they never skip (lead, 2026-12-07). The image puts the step helper on its PATH as `tofu`. The helper maps `init` to its test mode, read from the read-only mounted file `/step-helper-mode`, and `plan` to exit 0. Its modes include `term-pid1`. On a bad mode or a bad mode file, its function `run` writes the refusal to standard error and returns 2, and `main` returns: the helper does not call `os.Exit` (lead, 2026-12-08). The driver does not run Docker: the lane runs the target by hand and pastes its output in the pull request body (lead, 2026-12-08).
- Not part of this change: a CI job that runs `make launcher-pid1-smoke`. Agents do not edit the CI workflow files, so this is a separate task of the project owner (lead, 2026-12-07). The tasks file has it in its section "Owner task".

Out of scope:

- Per-step cgroups. ADR 414 rejects them: they need a writable cgroup file system, so a privileged pod, and the default pod of ADR 136 drops all capabilities.
- Limits of the CPU and the memory of a step. ADR 414 leaves them to the Job and the sandbox.
- A launcher that runs steps on macOS. The mode `run` stays Linux only (ADR 134 decision 1).
- A helper process of the launcher other than the sweep helper. A test guards this (task 1.8).
- `CAP_KILL` for the launcher. The sweep helper does the kill of a separate step user (lead, 2026-12-05).
- The orphan cleanup after a restart of the launcher in `pkg/launcher/run/stepstate.go` (from `130-138-launcher-steps-execution`). It does not change.

Depends on:

- `130-138-launcher-steps-execution` (pull request 4782): the step state, the audit sink `run.StepAudit` and the step flow that this change extends.
- Part 2 only: `launcher-step-user`, the change that runs a step as a separate step user. Task 0.3 is the gate.
- The struct-field preflight of `job.StepRecord.CleanupMode`: `rg -l 'StepRecord\{' --type go | wc -l` gives 34 files, more than 10. The preflight lands the field with the zero value first (task 0.2).
- No preflight for the two fields of `protocol.StepEnd`: `rg -l 'StepEnd\{' --type go | wc -l` gives 10 files, not more than 10.

## Usability

Where the path still costs the person time or surprises them:

- In mode `subreaper`, a crash of the launcher can leave processes on a host. The record cannot say which, because the launcher is gone. The guide says this, and tells the operator to run the launcher in a container for full cleanup.
- An operator who runs the launcher under an init (for example `docker run --init` or a pod with a shared process namespace) gets mode `subreaper`, not `pid1`. The start record names the mode, so the operator sees it in the first step log.
- A tool that starts a daemon on purpose, for example a credential agent, loses it at the end of the step. The guide says that a step cannot keep a process for the next step.
- Part 2: with a separate step user, the step user must be able to run the launcher binary. If it cannot, the sweep fails and the phase fails. The guide gives the file mode that the binary needs.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The launcher starts each step in its own process group, with a parent-death signal `SIGKILL` on Linux. (`pkg/launcher/run/sysproc_linux.go:11 (func sysProcAttr)`)
- After a step ends, the launcher sends `SIGKILL` to the group, then waits up to 5 seconds for the output pipe. (`pkg/launcher/run/step.go:245 (func execStep)`, `pkg/launcher/run/step.go:33 (const pumpWait)`)
- The launcher sends `SIGINT`, then `SIGKILL` after the grace period, to the group at a timeout or a cancel. (`pkg/launcher/run/step.go:308 (func interrupt)`, `pkg/launcher/run/step.go:321 (func wait)`)
- The launcher sets `PR_SET_DUMPABLE` and `PR_SET_NO_NEW_PRIVS` through a raw `prctl` call with local constants. (`cmd/dustpan-launcher/harden_linux.go:24 (func harden)`)
- The launcher handles `SIGTERM` and `SIGINT` and stops its phase. (`cmd/dustpan-launcher/main.go:118 (func runModeWith)`)
- The launcher writes its own lines into the log of a step with the prefix `dustpan-launcher: `. (`pkg/launcher/run/run.go:80 (const notePrefix)`, `pkg/launcher/run/step.go:269 (func note)`)
- The server checks a step end and audits a refusal as `runner.step.end-refused`. (`internal/api/runnerapi/session.go:1027 (func checkStepEnd)`, `internal/api/runnerapi/session.go:892 (const actionStepEndRefused)`)
- The server writes no audit entry for an accepted step end. (`internal/api/runnerapi/session.go:811 (func stepEnd)`)
- The type `launcher.StepUser` exists, with `Owner` and `Isolated`, but no production code uses it. No step runs as a separate step user, and the step command has no `Credential`. (`pkg/launcher/credentials.go:219 (type StepUser)`, `pkg/launcher/run/command.go:69`, `pkg/launcher/run/sysproc_linux.go:11 (func sysProcAttr)`; the evidence is under "Why")
- The launcher selects a helper mode by the base name of the program. (`pkg/launcher/launcher.go:144 (func Parse)`)
- The mode `run` stops with exit code 67 on a system other than Linux. (`pkg/launcher/volume_other.go:9 (func prepareVolume)`, `docs/reference/launcher.md`)

## ADR check

Each quote is copied from the file in `docs/adr/`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 414: The launcher sweeps the processes of a step, with no cgroup** (owner-tagged (owner, 2026-12-05), with sub-items tagged (lead, 2026-12-05); on main. This pull request adds wording refinements and the item "The step session", with a `## Changelog` entry).

- Decisions that apply: all.
- Changed by: -. Chain to the end: none. Its own changelog records the edits of this pull request.
- Current rule: this ADR.
- Quote (decision 3, owner): "As process 1, the launcher acts after a step ends or after a cancel. It ends every other process of its namespace, except itself and its own helpers."
- Quote (decision 3, owner): "The launcher uses `kill(-1, SIGKILL)`, because the call reaches the namespace only and spares the caller. If a helper of the launcher is a separate process, the launcher walks `/proc` instead and spares it."
- Quote (decision 3, lead): "The launcher calls `kill(-1, SIGKILL)` only after an explicit check that `getpid()` is 1. In the subreaper mode of decision 4, the sweep walks `/proc` instead. A test fails without the check."
- Quote (decision 3, lead): "When a step runs as another user, the sweep also runs a short-lived helper as that step user. The launcher starts it with the `CAP_SETUID` and `CAP_SETGID` that ADR 134 decision 11 already needs. The helper calls `kill(-1, SIGKILL)` and exits. `kill(-1)` skips the caller, so the helper is not affected. The launcher gets no `CAP_KILL`, and the pod keeps its capability set."
- Quote (decision 3, lead): "The helper is the launcher binary, started again as the step user. The launcher starts it after its own `kill(-1)` and waits for its end, at most until the bound of the sweep. A helper that passes the bound fails the sweep closed. The launcher has no `CAP_KILL`, so it has no permission to signal the step user, and its `kill(-1)` spares the helper. In the subreaper mode, the helper walks `/proc` as the launcher does, and it never calls `kill(-1)`."
- Quote (decision 3, lead): "The proof is a new scan of `/proc`. First, the scan must prove that it can see the processes of the step user. `/proc` is the one of the namespace of the launcher, and its mount hides no process. The scan also lists the running helper. That scan lists no process other than the launcher and its helpers. The return value of `kill(-1)` is not proof. The bound of the sweep applies to that scan: 64 rounds or 5 seconds. When the sweep reaches the bound, it fails closed."
- Quote (decision 3, lead): "The launcher reaps each orphan with `wait`. The new scan treats a reaped process as gone. It does not count a zombie that the launcher reaped."
- Quote (decision 3, lead): "The walk opens each target with `pidfd_open` and checks its identity, for example the start time in `/proc/<pid>/stat`. Then it signals the target with `pidfd_send_signal`."
- Quote (decision 3, lead): "Each step starts in its own session (`setsid`). So the step is the leader of a new session and of a new process group, and it has no controlling terminal."
- Quote (consequence): "In the subreaper mode, the sweep reaches only the processes below the launcher in the process tree."
- Quote (decision 4, owner): "The process-group kill stays as the fallback. Its record says that a process that calls `setsid()` can stay in that mode."
- Quote (decision 4, lead): "On Linux, a failed `prctl` refuses the step. The process-group mode is only for a platform with no subreaper. The group kill still runs first in every mode, as a layer."
- Quote (Not decided here): "The names of the modes, the field of the step record, the name of the helper mode and the failure path. The OpenSpec change `launcher-namespace-sweep` gives them."
- Quote (consequence): "The launcher needs no capability other than those that ADR 134 decision 11 already gives for a separate step user."
- Effect: this change is the implementation of ADR 414. The group kill runs first in each mode. Mode `process-group` alone is only for a platform with no subreaper. The helper mode is `dustpan-sweep-helper` (part 2). In mode `subreaper`, the scan of "the launcher and its helpers" is the set of the children of the launcher, because every orphan of a step is reparented to the launcher.
- Conflict: none. The owner's words "walks `/proc` instead and spares it" stay true: the launcher starts the helper after its own `kill(-1)`, and the launcher cannot signal the step user.

**ADR 134: The launcher contract** (owner-tagged: decisions 1, 5, 7 and 9 carry "(owner)", and "The project owner approved every decision of this ADR").

- Decisions that apply: 1, 2, 5, 9, 10 and 11, and the third open question.
- Changed by: ADR 199 changes decisions 4 and 6; ADR 330 extends decision 6; ADR 414 extends decisions 2, 5, 9 and 11 and answers the open question on limits. Chain to the end: ADR 199 (changed by ADR 286 and ADR 310), ADR 330 (extended by ADR 353), ADR 414 (none). ADR 199 and ADR 330 do not touch decisions 1, 2, 5, 9, 10 or 11.
- Current rule: this ADR, with ADR 199, 330 and 414.
- Quote (decision 2): "**Modes.** The launcher has four modes (`launcher.Parse`):"
- Quote (Changed by): "ADR 414 extends decision 2: the launcher binary also runs as the sweep helper of a separate step user."
- Quote (Changed by): "ADR 414 extends decision 5: each step starts in its own session, and the launcher also sweeps the processes that leave the process group."
- Quote (decision 5): "Each step runs in its own process group, with `PR_SET_NO_NEW_PRIVS`."
- Quote (decision 9): "After the grace period, 10 minutes for a step that changes resources and 10 seconds for any other step, it sends `SIGKILL` to the group. As the first process of a container, the launcher gets `SIGTERM` when Kubernetes or the runtime stops it."
- Quote (decision 10): "| 0 | The phase or sweep ended, and the server has its outcome, also a failure. | deletes the Job or sandbox |"
- Quote (decision 11): "The launcher ends the process group of each step before the next step starts, deletes the directory of the step at its end, and answers on the helper socket only during a step of the role `tool`."
- Quote (decision 11): "in a pod whose security context gives the launcher `CAP_SETUID` and `CAP_SETGID`. The default pod of ADR 136 drops all capabilities, so its steps run as the user of the launcher."
- Quote (open question): "Answered by ADR 414: does the launcher limit the CPU and the memory of a step, for example with a cgroup, or does it leave that to the Job and the sandbox? ADR 414 decision 8 leaves the limits to the Job and the sandbox."
- Effect: a step starts in its own step session. A new session is also a new process group, so the words "its own process group" of decision 5 stay true. The group kill stays and runs first. The sweep runs after it and before the next step. The sweep helper (part 2) is a fifth mode of `launcher.Parse`, selected by the base name `dustpan-sweep-helper`, as ADR 414 extends decision 2. It runs only with a separate step user, so only where the launcher has `CAP_SETUID` and `CAP_SETGID`. A failed sweep reports the failure and ends with code 0, so the runner deletes the Job or sandbox. No exit code is new.
- Conflict: none. Decision 1 says "It runs on Linux only"; the `process-group` mode of a macOS build runs no step.

**ADR 136: The Kubernetes coordinator** (owner-tagged: decisions 1, 3 and 10; decision 2 is not owner-tagged).

- Decisions that apply: 2.
- Changed by: ADR 139 extends decision 9; ADR 305 extends. Chain to the end: ADR 139 (ADR 282 supersedes its decision 4), ADR 305 (none). None of them touches decision 2.
- Current rule: this ADR, with ADR 139, 305.
- Quote: "`runAsNonRoot`, `allowPrivilegeEscalation: false`, all capabilities dropped and the `RuntimeDefault` seccomp profile."
- Effect: the sweep adds no capability. In the default pod, the steps run as the user of the launcher, so the `kill(-1)` of the launcher reaches them and no helper runs. `PR_SET_CHILD_SUBREAPER`, `pidfd_open` and `pidfd_send_signal` need no privilege.
- Conflict: none.

**ADR 278: Supported platforms are Linux and macOS** (owner-tagged: "Decided by the project owner").

- Decisions that apply: 1, 3 and 4.
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The supported platforms are Linux and macOS, on `amd64` and `arm64`. (owner)"
- Effect: the Linux code has the build constraint `linux`. The macOS build uses the existing `!linux` files and gets mode `process-group`, with its record. No other platform gets code.
- Conflict: none.

**Version 4 (tasks 1.6 and 4.4, lead, 2026-12-08).** The edits are test only: the step helper on the PATH of the image as `tofu`, its mode file, the mode `term-pid1`, and the smoke run by hand instead of in the driver. ADR 414 decision 2 says "A test proves this property", and decision 7 asks for a test for each escapee. The steps of task 4.4 are these tests; they still exist and run in `make launcher-pid1-smoke`. No API, route or production code changes. Conflict with ADR 414, 134, 136 or 278: none.

## Open questions

none

Questions considered and answered:

- Does `kill(-1, SIGKILL)` fit the `pid1` sweep? kill(2) answers it: "If pid equals -1, then sig is sent to every process for which the calling process has permission to send signals, except for process 1 (init)", and "on Linux the call kill(-1,sig) does not signal the calling process". pid_namespaces(7) limits it to the namespace: a process "can see (e.g., send signals with kill(2) ...) only processes contained in its own PID namespace and in descendants of that namespace". So it spares the launcher and reaches no process outside the container.
- Does `kill(-1)` spare the helpers of the launcher? The credential helper and the job proxy are goroutines of the launcher process (evidence above). In part 2, the sweep helper runs as the step user, and the launcher starts it after its own `kill(-1)`. The launcher cannot signal the step user, so no `kill(-1)` of the launcher reaches the helper. A test fails if the launcher starts another process of its own (task 1.8).
- Does a step run as a separate step user on main today? No (evidence under "Why"). So part 2 waits for `launcher-step-user` (task 0.3), and part 1 does not depend on it (lead, 2026-12-06).
- How does the sweep reach a separate step user with no `CAP_KILL`? In part 2, the sweep helper runs as the step user, so kill(2) allows its signals (lead, 2026-12-05).
- Can a hostile process of the step user stop the helper (part 2), for example with `ptrace`? It can make the helper fail, but the helper has no right beyond the step user. The scan of the launcher then finds the survivor, and the sweep fails closed.
- Does the end of PID 1 end the namespace? pid_namespaces(7): "If the "init" process of a PID namespace terminates, the kernel terminates all of the processes in the namespace via a SIGKILL signal."
- Can a step stop the launcher as PID 1 with `SIGKILL`? No. pid_namespaces(7): "Only signals for which the "init" process has established a signal handler can be sent to the "init" process by other members of the PID namespace. This restriction applies even to privileged processes". The launcher handles `SIGTERM` and `SIGINT`, so a step can stop its own phase only.
- Where does an escapee go when the launcher is not PID 1? PR_SET_CHILD_SUBREAPER(2const): an orphan is "reparented to the nearest still living ancestor subreaper". The flag is "not inherited by children created by fork(2) and clone(2)", so a step never gets it from the launcher.
- Is PID reuse a risk? In mode `pid1`, every process of the namespace except the launcher is a target, so a reused process ID is a target too. The walk of `/proc` opens each target with `pidfd_open`, then reads the start time again. If the start time is not the one of the scan, it sends no signal (lead, 2026-12-05). The launcher reads the `comm` name of a zombie child before it reaps it. Only the parent can reap a child, so the process ID cannot be reused between the read and the record.
- What does macOS offer? No `prctl`, no subreaper and no PID namespace: an orphan goes to `launchd`. The Go packages `syscall` and `golang.org/x/sys/unix` for `darwin` have no such call. So a macOS build uses mode `process-group`.
- Is the mode in the step record or only in the log? The owner decision says both. The step record is `job.StepRecord`, which the jobs API shows (lead, 2026-12-05).
- What happens on Linux when the subreaper call fails? The launcher refuses the step and fails the phase. Only macOS uses mode `process-group` (lead, 2026-12-05).
- Can the scan miss a process that it cannot see? Yes, under a `hidepid` mount, a `/proc` of another namespace, or `EACCES`. So the launcher checks the visibility before each scan, and a failure gives the reason `proc` (lead, 2026-12-05).
- Can the launcher hang on a stopped helper (part 2)? No. It waits in a goroutine and stops at the bound. It cannot signal the helper, so in mode `pid1` it exits, and the kernel ends the namespace (lead, 2026-12-05).
- How do the `pid1` tests get a PID namespace? An e2e step starts the launcher as PID 1 in a container: `docker run` with no privilege and `--cap-drop=ALL`. No test uses `unshare`, and no test skips (lead, 2026-12-05).
- Where do the `pid1` steps run, and with which image? From the image of `FROM scratch` with the static launcher and the static step helper, in the target `make launcher-pid1-smoke`, not in `make e2e` (lead, 2026-12-07). A `scratch` base pulls no image, so it is not a new test tool in CI and needs no digest. A CI job for the target is an owner task outside this change.

- Does the server keep the reason of a failed sweep? Yes. The step end carries `sweepFailure`, and the audit entry `runner.step.sweep-failed` stores it (lead, 2026-12-05).

Written by the PM for the owner decision of 2026-12-05 and the lead calls of 2026-12-05. Sources: https://man7.org/linux/man-pages/man2/kill.2.html, https://man7.org/linux/man-pages/man7/pid_namespaces.7.html, https://man7.org/linux/man-pages/man2/PR_SET_CHILD_SUBREAPER.2const.html, https://man7.org/linux/man-pages/man2/pidfd_open.2.html, https://man7.org/linux/man-pages/man2/pidfd_send_signal.2.html (man-pages 6.19).

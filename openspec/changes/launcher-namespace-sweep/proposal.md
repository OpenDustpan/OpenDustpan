---
version: 1
---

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
| A launcher sends a step end with no cleanup mode or with an unknown one. | The server answers 400 with code `invalid` and writes the audit entry `runner.step.end-refused`. | `make build-launcher` (a launcher of the same release as the server) |

Evidence for the claims above:

- The launcher ends a step with a kill of its process group only. Proof: `rg -n 'syscall\.Kill\(' pkg/launcher cmd/dustpan-launcher -g '!*_test.go'` gives one line: `pkg/launcher/run/step.go:282: if err := syscall.Kill(-pid, sig); ...` (func killGroup).
- No code on main sets the child subreaper flag. Proof: `rg -n 'SUBREAPER|SubReaper|subreaper' --type go .` gives no output.
- The launcher has no helper process of its own. Proof: `rg -n 'exec\.Command|exec\.Cmd' pkg/launcher cmd/dustpan-launcher --type go -g '!*_test.go'` gives only `pkg/launcher/run/step.go:300`, `:321` and `pkg/launcher/run/command.go:23`, `:67`. All four are the command of a step. The credential helper socket and the job proxy are goroutines of the launcher process.
- The launcher does not read its own process ID. Proof: `rg -n 'Getpid\(\)' pkg/launcher cmd/dustpan-launcher` gives no output.

## What Changes

- The launcher selects one cleanup mode at its start: `pid1` when its process ID is 1, else `subreaper` on Linux, else `process-group` on a platform with no subreaper (macOS). On Linux, a failed `prctl(PR_SET_CHILD_SUBREAPER, 1)` refuses the first step. There is no fallback on Linux (lead, 2026-12-05).
- Mode `pid1`: after each step, the launcher sends `kill(-1, SIGKILL)`, reaps and records each process, and repeats until its PID namespace holds only itself. A walk of `/proc` then checks that no process stays.
- Mode `subreaper`: after each step, the launcher kills and reaps each process whose parent is the launcher, and repeats until it has no child. Escapees of the step are its children, because the kernel reparents an orphan to the nearest subreaper.
- Mode `process-group`: the process-group kill that the launcher does today, with a record that a process that leaves the group can stay. This is the mode of a build for macOS. The mode `run` on macOS still stops with exit code 67 before the first step.
- Each sweep repeats until no process is left, with a cap of 64 rounds and 5 seconds. At the cap, or when a process stays, the launcher writes a record, fails the phase and starts no next step. The record names the bound that stopped the sweep: the rounds or the time.
- Each killed process gets one record with its process ID and its `comm` name only, never its environment or its command line.
- The launcher writes its mode to its log at the start, to the log of each step, and in the step end (NEW field `cleanupMode` of `protocol.StepEnd`). The server checks the value on an allowlist and stores it in the step record (NEW field `job.StepRecord.CleanupMode`). The jobs API shows it as `cleanupMode` of `JobStepRecord`.
- An e2e step proves that the end of the launcher as PID 1 ends every process of its namespace. The `pid1` tests run the launcher as PID 1 in a container with no privilege and all capabilities dropped. The unit tests cover mode `subreaper`.

Out of scope:

- Per-step cgroups. ADR 414 rejects them: they need a writable cgroup file system, so a privileged pod, and the default pod of ADR 136 drops all capabilities.
- Limits of the CPU and the memory of a step. ADR 414 leaves them to the Job and the sandbox.
- A launcher that runs steps on macOS. The mode `run` stays Linux only (ADR 134 decision 1).
- A helper process of the launcher. If one is added later, the `pid1` sweep must change from `kill(-1)` to a walk of `/proc` that spares it. A test guards this (task 1.8).
- The orphan cleanup after a restart of the launcher in `pkg/launcher/run/stepstate.go` (from `130-138-launcher-steps-execution`). It does not change.

Depends on:

- `130-138-launcher-steps-execution` (pull request 4782): the step state, the audit sink `run.StepAudit` and the step flow that this change extends.
- The struct-field preflight of `job.StepRecord.CleanupMode`: `rg -l 'StepRecord\{' --type go | wc -l` gives 34 files, more than 10. The preflight lands the field with the zero value first (task 0.2).

## Usability

Where the path still costs the person time or surprises them:

- In mode `subreaper`, a crash of the launcher can leave processes on a host. The record cannot say which, because the launcher is gone. The guide says this, and tells the operator to run the launcher in a container for full cleanup.
- An operator who runs the launcher under an init (for example `docker run --init` or a pod with a shared process namespace) gets mode `subreaper`, not `pid1`. The start record names the mode, so the operator sees it in the first step log.
- A tool that starts a daemon on purpose, for example a credential agent, loses it at the end of the step. The guide says that a step cannot keep a process for the next step.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- The launcher starts each step in its own process group, with a parent-death signal `SIGKILL` on Linux. (`pkg/launcher/run/sysproc_linux.go:11 (func sysProcAttr)`)
- After a step ends, the launcher sends `SIGKILL` to the group, then waits up to 5 seconds for the output pipe. (`pkg/launcher/run/step.go:245 (func execStep)`, `pkg/launcher/run/step.go:33 (const pumpWait)`)
- The launcher sends `SIGINT`, then `SIGKILL` after the grace period, to the group at a timeout or a cancel. (`pkg/launcher/run/step.go:308 (func interrupt)`, `pkg/launcher/run/step.go:321 (func wait)`)
- The launcher sets `PR_SET_DUMPABLE` and `PR_SET_NO_NEW_PRIVS` through a raw `prctl` call with local constants. (`cmd/dustpan-launcher/harden_linux.go`)
- The launcher handles `SIGTERM` and `SIGINT` and stops its phase. (`cmd/dustpan-launcher/main.go (func runMode, signal.Notify)`)
- The launcher writes its own lines into the log of a step with the prefix `dustpan-launcher: `. (`pkg/launcher/run/run.go:80 (const notePrefix)`, `pkg/launcher/run/step.go:269 (func note)`)
- The server checks a step end and audits a refusal as `runner.step.end-refused`. (`internal/api/runnerapi/session.go:986 (func checkStepEnd)`)
- The mode `run` stops with exit code 67 on a system other than Linux. (`pkg/launcher/volume_other.go (func prepareVolume)`, `docs/reference/launcher.md`)

## ADR check

Each quote is copied from the file in `docs/adr/`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 414: The launcher sweeps the processes of a step, with no cgroup** (owner-tagged (owner, 2026-12-05); in the pull request of the branch `pm/adr-launcher-namespace-sweep`, not on main yet).

- Decisions that apply: all.
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote (decision 3): "As process 1, the launcher acts after a step ends or after a cancel. It ends every other process of its namespace, except itself and its own helpers."
- Quote (decision 4): "The process-group kill stays as the fallback. Its record says that a process that calls `setsid()` can stay in that mode."
- Effect: this change is the implementation of ADR 414. The process-group kill still runs first after each step, in each mode. Mode `process-group` alone is only for a platform with no subreaper. On Linux, a failed subreaper call refuses the step (lead, 2026-12-05).
- Conflict: none.

**ADR 134: The launcher contract** (owner-tagged: decisions 1, 5, 7 and 9 carry "(owner)", and "The project owner approved every decision of this ADR").

- Decisions that apply: 1, 5, 9, 10 and 11, and the third open question.
- Changed by: ADR 199 changes decisions 4 and 6; ADR 330 extends decision 6. Chain to the end: ADR 199 (changed by ADR 286 and ADR 310), ADR 330 (extended by ADR 353). None of them touches decisions 1, 5, 9, 10 or 11. ADR 414 extends decisions 5, 9 and 11 and answers the open question.
- Current rule: this ADR, with ADR 199, 330.
- Quote (decision 5): "Each step runs in its own process group, with `PR_SET_NO_NEW_PRIVS`."
- Quote (decision 9): "After the grace period, 10 minutes for a step that changes resources and 10 seconds for any other step, it sends `SIGKILL` to the group. As the first process of a container, the launcher gets `SIGTERM` when Kubernetes or the runtime stops it."
- Quote (decision 10): "| 0 | The phase or sweep ended, and the server has its outcome, also a failure. | deletes the Job or sandbox |"
- Quote (decision 11): "The launcher ends the process group of each step before the next step starts, deletes the directory of the step at its end, and answers on the helper socket only during a step of the role `tool`."
- Quote (open question): "Does the launcher limit the CPU and the memory of a step, for example with a cgroup, or does it leave that to the Job and the sandbox?"
- Effect: the group kill stays. The sweep runs after it and before the next step. A failed sweep reports the failure and ends with code 0, so the runner deletes the Job or sandbox. No exit code is new.
- Conflict: none. Decision 1 says "It runs on Linux only"; the `process-group` mode of a macOS build runs no step.

**ADR 136: The Kubernetes coordinator** (owner-tagged: decisions 1, 3 and 10; decision 2 is not owner-tagged).

- Decisions that apply: 2.
- Changed by: ADR 139 extends decision 9; ADR 305 extends. Chain to the end: ADR 139 (ADR 282 supersedes its decision 4), ADR 305 (none). None of them touches decision 2.
- Current rule: this ADR, with ADR 139, 305.
- Quote: "`runAsNonRoot`, `allowPrivilegeEscalation: false`, all capabilities dropped and the `RuntimeDefault` seccomp profile."
- Effect: the sweep needs no capability. `kill(-1)` reaches the processes of the same user, and `PR_SET_CHILD_SUBREAPER` needs no privilege.
- Conflict: none.

**ADR 278: Supported platforms are Linux and macOS** (owner-tagged: "Decided by the project owner").

- Decisions that apply: 1, 3 and 4.
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "The supported platforms are Linux and macOS, on `amd64` and `arm64`. (owner)"
- Effect: the Linux code has the build constraint `linux`. The macOS build uses the existing `!linux` files and gets mode `process-group`, with its record. No other platform gets code.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Does `kill(-1, SIGKILL)` fit the `pid1` sweep? kill(2) answers it: "If pid equals -1, then sig is sent to every process for which the calling process has permission to send signals, except for process 1 (init)", and "on Linux the call kill(-1,sig) does not signal the calling process". pid_namespaces(7) limits it to the namespace: a process "can see (e.g., send signals with kill(2) ...) only processes contained in its own PID namespace and in descendants of that namespace". So it spares the launcher and reaches no process outside the container.
- Does `kill(-1)` spare the helpers of the launcher? The helpers are goroutines of the launcher process (evidence above), so yes. A test fails if the launcher starts a second process of its own (task 1.8).
- Does the end of PID 1 end the namespace? pid_namespaces(7): "If the "init" process of a PID namespace terminates, the kernel terminates all of the processes in the namespace via a SIGKILL signal."
- Can a step stop the launcher as PID 1 with `SIGKILL`? No. pid_namespaces(7): "Only signals for which the "init" process has established a signal handler can be sent to the "init" process by other members of the PID namespace. This restriction applies even to privileged processes". The launcher handles `SIGTERM` and `SIGINT`, so a step can stop its own phase only.
- Where does an escapee go when the launcher is not PID 1? PR_SET_CHILD_SUBREAPER(2const): an orphan is "reparented to the nearest still living ancestor subreaper". The flag is "not inherited by children created by fork(2) and clone(2)", so a step never gets it from the launcher.
- Is PID reuse a risk? In mode `pid1`, every process of the namespace except the launcher is a target, so a reused process ID is a target too. In both sweeps, the launcher reads the `comm` name of a zombie child before it reaps it, and only the parent can reap a child, so the process ID cannot be reused between the read and the record.
- What does macOS offer? No `prctl`, no subreaper and no PID namespace: an orphan goes to `launchd`. The Go packages `syscall` and `golang.org/x/sys/unix` for `darwin` have no such call. So a macOS build uses mode `process-group`.
- Is the mode in the step record or only in the log? The owner decision says both. The step record is `job.StepRecord`, which the jobs API shows (lead, 2026-12-05).
- What happens on Linux when the subreaper call fails? The launcher refuses the step and fails the phase. Only macOS uses mode `process-group` (lead, 2026-12-05).
- How do the `pid1` tests get a PID namespace? An e2e step starts the launcher as PID 1 in a container: `docker run` with no privilege and `--cap-drop=ALL`. No test uses `unshare`, and no test skips (lead, 2026-12-05).

Written by the PM for the owner decision of 2026-12-05. Sources: https://man7.org/linux/man-pages/man2/kill.2.html, https://man7.org/linux/man-pages/man7/pid_namespaces.7.html, https://man7.org/linux/man-pages/man2/PR_SET_CHILD_SUBREAPER.2const.html (man-pages 6.19).

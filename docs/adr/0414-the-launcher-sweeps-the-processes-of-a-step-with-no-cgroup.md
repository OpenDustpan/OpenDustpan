# 414. The launcher sweeps the processes of a step, with no cgroup

Status: accepted · 2026-12-05. Records a decision of the project owner of 5 December 2026, relayed by the lead

Changed by:

- ADR 416 changes decision 2: the workload supervisor runs as PID 1 on Kubernetes.

Changes:

- Extends ADR 134 decision 2: the launcher binary also runs as the sweep helper of a separate step user.
- Extends ADR 134 decision 5: a step runs in its own session, so also in its own process group. The launcher also sweeps the processes that leave the group.
- Extends ADR 134 decision 9: after the `SIGKILL` to the group, the launcher sweeps the rest of the processes of the step.
- Extends ADR 134 decision 11: before the next step starts, the launcher ends every process of the step, not only its process group.
- Extends ADR 134: answers its open question on limits of the CPU and the memory of a step.

## Context

ADR 134 decision 5 puts each step in its own process group. At a timeout or a cancel, decision 9 sends `SIGKILL` to that group.

A process of a step can call `setsid()` or `setpgid()`. Then it leaves the process group of the step, and `kill(-pgid)` misses it. The process can stay after the step, during the next step, or after the job.

A cgroup for each step can end every process of the step. But the launcher can make a cgroup only with a writable cgroup file system, so only in a privileged pod. The default pod of ADR 136 decision 2 has "all capabilities dropped".

The Linux kernel gives two tools that need no privilege (man-pages 6.19):

- pid_namespaces(7): when the init process of a PID namespace ends, "the kernel terminates all of the processes in the namespace". In a container, the launcher is the first process (ADR 134 decision 9).
- kill(2): with a pid of -1, the kernel sends the signal "to every process for which the calling process has permission to send signals". It skips "process 1 (init)". Also: "on Linux the call kill(-1,sig) does not signal the calling process". pid_namespaces(7) limits the call to the PID namespace of the caller and its descendants.
- kill(2) on permission: a sender with no `CAP_KILL` needs a match of user IDs. The man page says: "the real or effective user ID of the sending process must equal the real or saved set-user-ID of the target process". So the `kill(-1)` of the launcher misses the processes of a step that runs as another user (ADR 134 decision 11).
- PR_SET_CHILD_SUBREAPER(2const): an orphan is "reparented to the nearest still living ancestor subreaper". The flag is "not inherited by children created by fork(2) and clone(2)".

macOS has no PID namespace, no `prctl` and no subreaper. An orphan goes to `launchd`.

## Decision

1. **No cgroup for each step (owner, 2026-12-05).** The launcher makes no cgroup. A cgroup needs a writable cgroup file system, so a privileged pod, and the default pod of ADR 136 drops all capabilities.
2. **The launcher as PID 1 (owner, 2026-12-05).** In a container, the launcher is process 1 of its PID namespace. When it ends, also in a crash, the kernel ends every process of the namespace. So a crash of the launcher in a container leaves no process. A test proves this property.
3. **The sweep after each step (owner, 2026-12-05).**
   - As process 1, the launcher acts after a step ends or after a cancel. It ends every other process of its namespace, except itself and its own helpers.
   - The launcher uses `kill(-1, SIGKILL)`, because the call reaches the namespace only and spares the caller. If a helper of the launcher is a separate process, the launcher walks `/proc` instead and spares it.
   - Each kill writes a record with the process ID and the `comm` name only. A record never holds the environment of a process.
   - **The PID 1 check (lead, 2026-12-05).** The launcher calls `kill(-1, SIGKILL)` only after an explicit check that `getpid()` is 1. In the subreaper mode of decision 4, the sweep walks `/proc` instead. A test fails without the check.
   - **The separate step user (lead, 2026-12-05).** When a step runs as another user, the sweep also runs a short-lived helper as that step user. The launcher starts it with the `CAP_SETUID` and `CAP_SETGID` that ADR 134 decision 11 already needs. The helper calls `kill(-1, SIGKILL)` and exits. `kill(-1)` skips the caller, so the helper is not affected. The launcher gets no `CAP_KILL`, and the pod keeps its capability set.
   - **The helper and the kill of the launcher (lead, 2026-12-05).** The helper is the launcher binary, started again as the step user. The launcher starts it after its own `kill(-1)` and waits for its end, at most until the bound of the sweep. A helper that passes the bound fails the sweep closed. The launcher has no `CAP_KILL`, so it has no permission to signal the step user, and its `kill(-1)` spares the helper. In the subreaper mode, the helper walks `/proc` as the launcher does, and it never calls `kill(-1)`.
   - **The proof of a sweep (lead, 2026-12-05).** The proof is a new scan of `/proc`. First, the scan must prove that it can see the processes of the step user. `/proc` is the one of the namespace of the launcher, and its mount hides no process. The scan also lists the running helper. That scan lists no process other than the launcher and its helpers. The return value of `kill(-1)` is not proof. The bound of the sweep applies to that scan: 64 rounds or 5 seconds. When the sweep reaches the bound, it fails closed.
   - **The reap (lead, 2026-12-05).** The launcher reaps each orphan with `wait`. The new scan treats a reaped process as gone. It does not count a zombie that the launcher reaped.
   - **The walk of `/proc` (lead, 2026-12-05).** The walk opens each target with `pidfd_open` and checks its identity, for example the start time in `/proc/<pid>/stat`. Then it signals the target with `pidfd_send_signal`.
   - **The step session (lead, 2026-12-05).** Each step starts in its own session (`setsid`). So the step is the leader of a new session and of a new process group, and it has no controlling terminal. The group kill of ADR 134 decision 5 sends its signal to that process group.
4. **The subreaper when the launcher is not PID 1 (owner, 2026-12-05).**
   - On a host, in dev mode or in a VM with its own init, the launcher sets `PR_SET_CHILD_SUBREAPER`. So the kernel reparents escapees of a step to the launcher.
   - The process-group kill stays as the fallback. Its record says that a process that calls `setsid()` can stay in that mode.
   - **The reading of the fallback (lead, 2026-12-05).** On Linux, a failed `prctl` refuses the step. The process-group mode is only for a platform with no subreaper. The group kill still runs first in every mode, as a layer.
5. **macOS (owner, 2026-12-05).** macOS has no subreaper, so a macOS build uses the process-group fallback, with its record. The mode `run` stays Linux only (ADR 134 decision 1).
6. **The launcher records its mode (owner, 2026-12-05).** The launcher writes its cleanup mode to its log and to the step record. A fallback is never silent.
7. **Tests (owner, 2026-12-05).** The sweep ends a `setsid()` escapee and a double-fork daemon, each in its own test. Each guard has a test that fails without the guard.
8. **Limits are not the launcher's (owner, 2026-12-05).** The launcher does not limit the CPU or the memory of a step. The Job and the sandbox set those limits. This answers the open question of ADR 134.

## Not decided here

- The names of the modes, the field of the step record, the name of the helper mode and the failure path. The OpenSpec change `launcher-namespace-sweep` gives them.

## Consequences

- The launcher needs no capability other than those that ADR 134 decision 11 already gives for a separate step user.
- In a container, no process of a step stays after the step or after the launcher.
- Outside a container, a crash of the launcher can leave processes. The record of the mode tells the operator so.
- In the subreaper mode, the sweep reaches only the processes below the launcher in the process tree. A process that a step starts outside that tree, for example through a system service, can stay.
- A tool cannot keep a process from one step to the next step.
- ADR 134 has no open question on limits now.

## Changelog

- 2026-12-05, wording refinement (this ADR, lead): decision 3, "The helper and the kill of the launcher". Before: "and waits for its end. The launcher has no permission to signal the step user, so its `kill(-1)` spares the helper." After: the wait ends at the bound of the sweep. A helper that passes the bound fails the sweep closed. The sentence names `CAP_KILL`. Intent: "The bound of the sweep applies" and "The launcher gets no `CAP_KILL`" in decision 3.
- 2026-12-05, wording refinement (this ADR, lead): decision 3, "The proof of a sweep". The added text says that the scan must first prove that it can see. It names the mount and the running helper. Intent: a scan that cannot see a process is not proof, and the sweep "fails closed".
- 2026-12-05, wording refinement (this ADR, lead): Consequences. Added the item on what the subreaper mode cannot reach. Intent: decision 4 "the kernel reparents escapees of a step to the launcher", which applies only to the processes below the launcher.
- 2026-12-05, update (this ADR, lead call of 2026-12-05): decision 3 gets the item "The step session". The "Changes" item for ADR 134 decision 5 now says that a step runs in its own session. Before: "a step still runs in its own process group". ADR 134 gets the reverse "Changed by" item. A new session also makes a new process group, so the words of ADR 134 decision 5 stay true.

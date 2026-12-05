# 414. The launcher sweeps the processes of a step, with no cgroup

Status: accepted · 2026-12-05. Records a decision of the project owner of 5 December 2026, relayed by the lead

Changes:

- Extends ADR 134 decision 5: a step still runs in its own process group. The launcher also sweeps the processes that leave the group.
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
- PR_SET_CHILD_SUBREAPER(2const): an orphan is "reparented to the nearest still living ancestor subreaper". The flag is "not inherited by children created by fork(2) and clone(2)".

macOS has no PID namespace, no `prctl` and no subreaper. An orphan goes to `launchd`.

## Decision

1. **No cgroup for each step (owner, 2026-12-05).** The launcher makes no cgroup. A cgroup needs a writable cgroup file system, so a privileged pod, and the default pod of ADR 136 drops all capabilities.
2. **The launcher as PID 1 (owner, 2026-12-05).** In a container, the launcher is process 1 of its PID namespace. When it ends, also in a crash, the kernel ends every process of the namespace. So a crash of the launcher in a container leaves no process. A test proves this property.
3. **The sweep after each step (owner, 2026-12-05).**
   - As process 1, the launcher acts after a step ends or after a cancel. It ends every other process of its namespace, except itself and its own helpers.
   - The launcher uses `kill(-1, SIGKILL)`, because the call reaches the namespace only and spares the caller. If a helper of the launcher is a separate process, the launcher walks `/proc` instead and spares it.
   - Each kill writes a record with the process ID and the `comm` name only. A record never holds the environment of a process.
4. **The subreaper when the launcher is not PID 1 (owner, 2026-12-05).**
   - On a host, in dev mode or in a VM with its own init, the launcher sets `PR_SET_CHILD_SUBREAPER`. So the kernel reparents escapees of a step to the launcher.
   - The process-group kill stays as the fallback. Its record says that a process that calls `setsid()` can stay in that mode.
5. **macOS (owner, 2026-12-05).** macOS has no subreaper, so a macOS build uses the process-group fallback, with its record. The mode `run` stays Linux only (ADR 134 decision 1).
6. **The launcher records its mode (owner, 2026-12-05).** The launcher writes its cleanup mode to its log and to the step record. A fallback is never silent.
7. **Tests (owner, 2026-12-05).** The sweep ends a `setsid()` escapee and a double-fork daemon, each in its own test. Each guard has a test that fails without the guard.
8. **Limits are not the launcher's (owner, 2026-12-05).** The launcher does not limit the CPU or the memory of a step. The Job and the sandbox set those limits. This answers the open question of ADR 134.

## Not decided here

- The names of the modes, the field of the step record, the bound of the sweep and the failure path. The OpenSpec change `launcher-namespace-sweep` gives them.

## Consequences

- The launcher needs no capability to end the processes of a step.
- In a container, no process of a step stays after the step or after the launcher.
- Outside a container, a crash of the launcher can leave processes. The record of the mode tells the operator so.
- A tool cannot keep a process from one step to the next step.
- ADR 134 has no open question on limits now.

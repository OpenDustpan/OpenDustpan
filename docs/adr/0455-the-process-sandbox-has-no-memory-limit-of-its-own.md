# 455. The sandbox `process` has no memory limit of its own

Status: proposed · 2026-12-22. A decision of the lead of 22 December 2026 on the limits of the isolation `process`. It waits for the project owner.

Changes:

- Changes ADR 137 decision 7: a sandbox of the isolation `process` has a CPU limit and no memory limit. The operator limits the runner and its sandbox together. The decision does not change for `gvisor` and `firecracker`.

## Context

ADR 137 decision 7 gives each sandbox a CPU limit and a memory limit. On
Linux, a memory limit for a group of processes needs a control group. An
ordinary user can make one only below a control group that the system gave to
this user. The sandbox `process` runs as an ordinary user, and the runner
refuses to start it as root. So the runner cannot make the limit by itself. A
limit for each process (`RLIMIT_AS`) is no replacement: a step can start more
processes, and the tools reserve much more address space than they use.

The sandbox `process` has no kernel boundary. It is for tests and for a
developer machine (ADR 137 decision 2).

## Decision

1. **The CPU limit.** The runner limits the processors of a sandbox of the
   isolation `process` with the CPU affinity of its processes. A step cannot
   change it.
2. **No memory limit of its own.** A sandbox of the isolation `process` has no
   memory limit and no limit of the number of its processes. The guide gives a
   systemd unit that limits the runner and its sandbox together, with
   `MemoryMax=` and `TasksMax=`.
3. **Nothing in silence.** When the operator sets a memory limit and the
   isolation is `process`, the runner refuses to start. The error names the two
   settings of the systemd unit. The runner also logs a warning at each start
   that the sandbox has no memory limit.
4. **The API shows it.** The entry of a runner in the API says that its sandbox
   has no memory limit, next to its network (ADR 440).
5. **The other isolations.** The isolations `gvisor` and `firecracker` keep both
   limits.

## Consequences

- A person with one Linux machine needs no root and no setup of control groups
  for the first run.
- With no systemd unit, a step that uses too much memory can slow down the
  machine or make its kernel end other programs.
- With the systemd unit, the limit holds for the runner and its step together.
  The kernel can also end the runner. The claim then expires, as for each runner
  that stops.
- A person who administers a pool sees which runners have no memory limit.

## Alternatives

- A control group that systemd gives to the runner (`Delegate=yes`): the runner
  could then make a limit for each sandbox. It needs systemd and more code. It
  can come later as an addition.
- A limit that the runner ignores with a warning: the operator would think that
  the limit holds.

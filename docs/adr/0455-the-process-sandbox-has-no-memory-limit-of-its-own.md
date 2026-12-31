# 455. The sandbox `process` has no memory limit of its own

Status: accepted · 2026-12-31. Records the decision of the project owner (owner, 2026-12-31) on the limits of the isolation `process`.

Changes:

- Changes ADR 137 decision 7: for the isolation `process`, a sandbox has a CPU
  limit and no memory limit or process-count limit of its own. The service
  budget is shared. The operator limits the runner service with systemd
  `MemoryMax=` and `TasksMax=`. The decision does not change for `gvisor` and
  `firecracker`.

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

A request in a scheduler is not an enforced limit.
[Kubernetes resource limits](https://kubernetes.io/docs/concepts/configuration/manage-resources-containers/)
show the difference between a scheduling request and enforcement. A limit on
the service of the runner does not enforce a memory budget for each workload.

## Decision

1. **The CPU limit (owner, 2026-12-31).** The runner limits the processors of
   a sandbox of the isolation `process` with the CPU affinity of its processes.
   A step cannot change it. CPU enforcement stays.
2. **No memory limit of its own (owner, 2026-12-31).** A sandbox of the
   isolation `process` has no memory limit and no limit of the number of its
   processes. The runner guide must show runner operators how to apply systemd
   [MemoryMax and TasksMax](https://www.freedesktop.org/software/systemd/man/261/systemd.resource-control.html)
   to the runner service. The service budget is shared: it covers the runner
   and its steps together, and a step can use all of it.
3. **Refuse startup on a memory cap (owner, 2026-12-31).** When the operator
   requests a memory cap for a sandbox and the isolation is `process`, the
   runner refuses to start. The error names `MemoryMax=` and `TasksMax=`. The
   runner also logs a warning at each start that the sandbox has no memory
   limit.
4. **The API advertises it (owner, 2026-12-31).** The runner API advertises
   `memoryLimit` as `unsupported` for the isolation `process` and for each
   unknown isolation. This field belongs to the runner capability description,
   next to `network` (ADR 440). A runner with the isolation `kubernetes`,
   `gvisor` or `firecracker` advertises `memoryLimit` as `sandbox`.
5. **A capable sandbox for per-workload limits (owner, 2026-12-31).** A pool
   that requires enforced per-workload memory limits must select a capable
   sandbox: `kubernetes`, `gvisor` or `firecracker`. It must not select
   `process`.
6. **The other isolations (owner, 2026-12-31).** The isolations `gvisor` and
   `firecracker` keep both limits.

## Consequences

- A person with one Linux machine needs no root and no setup of control groups
  for the first run.
- Without the systemd unit, a step that uses too much memory can slow down the
  machine or make its kernel end other programs.
- With the systemd unit, the limit holds for the runner and its steps
  together. The service budget is shared. The kernel can also end the runner.
  The claim then expires, as for each runner that stops.
- A pool administrator sees which runners have no enforced memory limit.
- A pool that requires enforced per-workload limits selects `kubernetes`,
  `gvisor` or `firecracker`.

## Alternatives

- A control group that systemd gives to the runner (`Delegate=yes`): the runner
  could then make a limit for each sandbox. It needs systemd and more code. It
  can come later as an addition.
- A limit that the runner ignores with a warning: the operator would think that
  the limit holds.

---
version: 1
---

Issue: none. The lead asked for this change on 2026-12-22, for ADR 455.

## Why

**Persona: pool administrator.** A pool administrator lets a runner with the isolation `process` join. By ADR 455, its sandbox has no memory limit. The operator of the machine sees a warning in the log of the runner. The pool administrator sees nothing. They want to see in the server which runners can let a step use all the memory of their machine.

Evidence (origin/main at the time of this change):

- `runnerJSON` in internal/api/runnerpools/admin.go has `isolation` and no field for the limits.
- docs/reference/runner-api.md lists the fields of a runner entry, and none names a memory limit.

## What Changes

- An entry of the runner list has the new field `memoryLimit`. It is `none` for the isolation `process`, and `sandbox` for `kubernetes`, `gvisor` and `firecracker`.
- The value comes from the isolation that the server stored at the join. The runner does not send it. An isolation that the server does not know gives `none`, so that a reader never sees a limit that nobody checked.
- The guide of the runner pools says what `none` means, and names `MemoryMax=` and `TasksMax=`.

## Not in this change

- The refusal of a memory limit by the runner, its warning and the systemd unit are in `OpenDustpan/dustpan-runner`.
- The server does not know if the operator uses the systemd unit. The field speaks about the sandbox only.

## Usability

- The value is a word, not a flag, so a later value, for example for a control group that systemd gives to the runner, does not break a reader.

## ADR check

**ADR 455: The sandbox `process` has no memory limit of its own.** Decision 4 asks for this field. No conflict.

**ADR 137: The machine coordinator.** Decision 7 gives the other isolations of the machine coordinator a memory limit. The value `sandbox` says this. No conflict.

**ADR 440: The sandbox `process` uses the network of the host.** The new field is next to `network`, and follows the same rule for an unknown isolation. No conflict.

## Open questions

1. Does the project owner confirm ADR 455? It is a decision of the lead of 2026-12-22. The recommendation is yes: the alternative needs systemd and more code, and can come later.

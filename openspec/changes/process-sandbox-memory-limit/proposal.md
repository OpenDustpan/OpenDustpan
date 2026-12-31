---
version: 1
---

Issue: none. The lead asked for this change on 2026-12-22, for ADR 455. The project owner accepted ADR 455 on 2026-12-31 (owner, 2026-12-31).

## Why

**Persona: pool administrator.** A pool administrator lets a runner with the isolation `process` join. By ADR 455, its sandbox has no memory limit of its own. The operator of the machine sees a warning in the log of the runner. The pool administrator sees nothing. They want to see in the server which runners can let a step use all the memory of their machine. A pool administrator who requires an enforced memory limit for each workload must select a capable sandbox.

Evidence (origin/main at the time of this change):

- `runnerJSON` in internal/api/runnerpools/admin.go has `isolation` and no field for the limits.
- docs/reference/runner-api.md lists the fields of a runner entry, and none names a memory limit.

## What Changes

- An entry of the runner list has the new field `memoryLimit`. It advertises `unsupported` for the isolation `process`, and `sandbox` for `kubernetes`, `gvisor` and `firecracker`.
- The value comes from the isolation that the server stored at the join. The runner does not send it. An isolation that the server does not know advertises `unsupported`, so that a reader never sees a limit that nobody checked.
- The runner API reference describes `memoryLimit` as the capability of the sandbox to enforce a memory limit for each workload.
- The guide of the runner pools says what `unsupported` means. It shows runner operators how to apply systemd `MemoryMax=` and `TasksMax=` to the runner service. It states that the service budget is shared by the runner and its steps together. It says that a pool that requires enforced per-workload limits must select `kubernetes`, `gvisor` or `firecracker`, not `process`.

## Not in this change

- The refusal of a memory cap by the runner, its warning and the systemd unit are in `OpenDustpan/dustpan-runner` (PR #7). The runner refuses startup when the operator requests a memory cap for a `process` sandbox and names `MemoryMax=` and `TasksMax=`.
- The server does not know if the operator applies the systemd unit. The field speaks about the sandbox only.

## Usability

- The value is a word, not a flag, so a later value, for example for a control group that systemd gives to the runner, does not break a reader.
- A pool administrator reads `unsupported` and knows that the runner has no per-workload memory limit. The guide states the shared service budget and the isolation that a pool with enforced per-workload limits selects.

## ADR check

**ADR 455: The sandbox `process` has no memory limit of its own (accepted, owner, 2026-12-31).** Decision 4: "The runner API advertises `memoryLimit` as `unsupported` for the isolation `process` and for each unknown isolation. This field belongs to the runner capability description, next to `network` (ADR 440). A runner with the isolation `kubernetes`, `gvisor` or `firecracker` advertises `memoryLimit` as `sandbox`." Decision 5: "A pool that requires enforced per-workload memory limits must select a capable sandbox: `kubernetes`, `gvisor` or `firecracker`. It must not select `process`." This change gives the field. Owner-tagged: yes (owner, 2026-12-31). Changed by: none. Current rule: this ADR.

**ADR 137: The machine coordinator (accepted).** Decision 7, as changed by ADR 455: "For `process`, it enforces the CPU limit with the CPU affinity of the processes of the sandbox. A step cannot change it. There is no memory limit and no limit of the number of its processes. The operator limits the runner service with systemd `MemoryMax=` and `TasksMax=`. The service budget is shared by the runner and its steps. A pool that requires enforced per-workload memory limits selects a capable sandbox, not `process` (ADR 455)." Owner-tagged: yes (decision 2 carries "(owner)"). Changed by: ADR 139, ADR 330, ADR 430, ADR 440, ADR 455. Current rule: this ADR, with ADR 139, 330, 430, 440 and 455. The value `sandbox` says that the other isolations keep their memory limit. No conflict.

**ADR 440: The sandbox `process` uses the network of the host, and the operator names it (accepted, owner, 2026-12-22).** "The API names the network of each runner, so an administrator of a pool sees which runners use the network of their host." The new field is next to `network`, and follows the same rule for an unknown isolation. Owner-tagged: no in the decision text (the status records the owner decision of 22 December 2026). Changed by: none. Current rule: this ADR. No conflict.

## Open questions

Open questions: none. The owner decided on 2026-12-31 (owner, 2026-12-31). The questions considered were:

- Does the project owner accept ADR 455? Yes. ADR 455 is accepted on 2026-12-31.
- Which value does `memoryLimit` give for `process`? `unsupported`. An enforced per-workload limit needs a capable sandbox.
- How does an operator limit a `process` runner? Apply systemd `MemoryMax=` and `TasksMax=` to the runner service. The budget is shared.
- Where does the runner refusal live? In `OpenDustpan/dustpan-runner` (PR #7).

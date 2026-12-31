## Context

The server stores the isolation of a runner at its join (`runner.Runner.Isolation`). ADR 455 (accepted, owner, 2026-12-31) makes the memory capability a result of the isolation, so no new column and no migration is necessary. The sandbox `process` has no memory limit of its own. The operator limits the runner service with systemd `MemoryMax=` and `TasksMax=`, and the service budget is shared. The change `process-sandbox-host-network` adds the field `network` in the same way. This change lands after it.

## Decisions

1. **One function decides.** `runner.Isolation` gets the method `MemoryLimit() MemoryLimit` in pkg/runner. `MemoryLimit` is a string type with the constants `MemoryLimitUnsupported` (`unsupported`) and `MemoryLimitSandbox` (`sandbox`). The API handler calls it and has no rule of its own.
2. **An allowlist.** Only `kubernetes`, `gvisor` and `firecracker` give `sandbox`. The isolation `process`, an empty isolation and each unknown isolation give `unsupported`. The server never advertises an enforced limit that it cannot derive from a known isolation.
3. **A shared service budget is not a per-workload limit.** A `process` runner advertises `unsupported`. The guide says that systemd `MemoryMax=` and `TasksMax=` limit the runner service and its steps together, and that a step can use the whole budget. A pool that requires enforced per-workload limits selects `kubernetes`, `gvisor` or `firecracker`. This change adds no pool setting for memory limits.
4. **The runner refuses a sandbox cap.** In `OpenDustpan/dustpan-runner` (PR #7), a request for a memory cap with the isolation `process` fails startup and names `MemoryMax=` and `TasksMax=`. The server does not take the value `memoryLimit` from the runner.

## Contract

- `pkg/runner`: `type MemoryLimit string`; `MemoryLimitUnsupported MemoryLimit = "unsupported"`; `MemoryLimitSandbox MemoryLimit = "sandbox"`; `func (k Isolation) MemoryLimit() MemoryLimit`.
- Runner list API: `GET /api/dustpan/v1/namespaces/{namespace}/runner-pools/{pool}/runners`, action `namespace:read-runners`, no status or error change. Each entry gains `"memoryLimit": "unsupported" | "sandbox"`. `unsupported` is the value for `process`, the empty isolation and an unknown isolation. `sandbox` is the value for `kubernetes`, `gvisor` and `firecracker`.
- No stored schema change.

## Risks

- A reader can take `unsupported` for an error. The guide states that `unsupported` means that the sandbox has no memory limit of its own, and that systemd limits the service and its steps together. The reference says so too.
- A pool administrator can believe that the service budget enforces a limit for each workload. The guide states clearly that the service budget is shared, and that a pool that requires enforced per-workload limits must select a capable sandbox.

## Context

The server stores the isolation of a runner at its join (`runner.Runner.Isolation`). ADR 455 makes the memory limit a result of the isolation, so no new column and no migration is necessary. The change `process-sandbox-host-network` adds the field `network` in the same way. This change lands after it.

## Decisions

1. **One function decides.** `runner.Isolation` gets the method `MemoryLimit() MemoryLimit` in pkg/runner. `MemoryLimit` is a string type with the constants `MemoryLimitNone` (`none`) and `MemoryLimitSandbox` (`sandbox`). The API handler calls it and has no rule of its own.
2. **An allowlist.** Only `kubernetes`, `gvisor` and `firecracker` give `sandbox`. Each other value gives `none`.

## Risks

- A reader can take `none` for a runner with no limit at all. The operator can limit the runner and its sandbox together with systemd. The reference says so.

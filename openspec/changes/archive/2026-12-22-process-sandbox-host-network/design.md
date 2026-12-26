## Context

The server stores the isolation of a runner at its join (`runner.Runner.Isolation`). ADR 440 makes the network a result of the isolation, so no new column and no migration is necessary.

## Decisions

1. **One function decides.** `runner.Isolation` gets the method `Network() Network` in pkg/runner. `Network` is a string type with the constants `NetworkHost` (`host`) and `NetworkSeparate` (`separate`). The API handler calls it and has no rule of its own.
2. **An allowlist.** Only `kubernetes`, `gvisor` and `firecracker` give `separate`. Each other value gives `host`.
3. **`separate`, not a promise of a limit.** A separate network can still reach the network of the host through a NAT or the cluster network. The reference says so.

## Risks

- A reader can take `separate` for an egress limit. The reference says that it is none.

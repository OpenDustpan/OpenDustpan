## Context

`launcher-step-user` adds `CapabilitySets`, `ReadCapabilitySets` and `CheckLauncherCapabilities` in pkg/runner/capability.go, and applies the rule only with a step user. This change adds the case with no step user.

## Decisions

1. **The drop.** In `run` mode with no step user, before the session exchange, the launcher calls `unix.Capset` with permitted, effective and inheritable empty on each thread through `syscall.AllThreadsSyscall(SYS_CAPSET, ...)`. The kernel then empties the ambient set, because it keeps only capabilities that are permitted and inheritable. An error from the call, `ENOTSUP` included, ends the launcher with `ExitSandbox`.
2. **The check after the drop.** The launcher reads the sets of every thread again with `ReadCapabilitySets`, and refuses threads that differ. `CheckLauncherCapabilities` with no step user requires permitted, effective and ambient empty and `NoNewPrivs` 1. The check does not trust the drop: it is a defense-in-depth layer that does not rely on the return value of `capset`.
3. **The bounding set.** Not checked and not changed. A drop from the bounding set needs `CAP_SETPCAP`. So a non-root launcher with a full bounding set and no step user passes.
4. **The `copy` mode and the child.** Not changed.

## Layers (defense in depth)

| Layer | Guard | Hostile case | Removal test |
| --- | --- | --- | --- |
| Point of use: the drop | `capset` on each thread; any error gives `ExitSandbox`. | `capset` returns `ENOTSUP`. | `TestDropWithoutStepUser` row `capset ENOTSUP`; `TestEachStepOfAPrivilegedLauncherHasNoCapability` |
| Boundary: `runner.CheckLauncherCapabilities` | No step user: permitted, effective and ambient empty, `NoNewPrivs` 1. | One bit in permitted, effective or ambient; `NoNewPrivs` 0; a full bounding set (passes). | `TestCheckLauncherCapabilities`, `TestARunWithNoStepUserRefusesACapability`, `TestARunWithNoStepUserRefusesASecondRead` |

## Risks

- A step that relies on a default capability of a root launcher, for example `CAP_DAC_OVERRIDE`, fails after this change. The guide says so.
- A launcher built with cgo stops at the start (`ENOTSUP`). The build test of `launcher-step-user` task 2.21 finds this before a release.

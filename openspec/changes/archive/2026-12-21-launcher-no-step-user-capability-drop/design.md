## Context

`launcher-step-user` adds `CapabilitySets`, `ReadCapabilitySets` and `CheckLauncherCapabilities` in pkg/runner/capability.go, and applies the rule only with a step user. This change adds the case with no step user.

## Decisions

1. **The drop.** In `run` mode with no step user, before the launcher reads the handoff, it locks its goroutine to a thread and reads the sets of the thread with `unix.Capget`. With empty sets, it goes on. Else it calls `unix.Capset` with permitted, effective and inheritable empty on that thread, and calls `unix.Exec` with its own binary, its own arguments and the variable `DUSTPAN_LAUNCHER_RESTARTED`. `capset` changes one thread only. `execve` ends the other threads, and the process keeps the credentials of the calling thread. `harden` sets `no_new_privs` before, so `execve` does not give user 0 the capabilities of the bounding set again. The kernel empties the ambient set, because it keeps only capabilities that are permitted and inheritable. An error from a call ends the launcher with `ExitSandbox`. A second start that holds a capability ends with `ExitSandbox`, so a system that gives capabilities back at `execve` makes no loop.
   - Refused: `syscall.AllThreadsSyscall(SYS_CAPSET, ...)`. It gives the same sets, but it needs two `unsafe.Pointer` conversions with a lint exception. golang.org/x/sys has no helper for all threads.
   - Refused: `unix.Capset` alone. The other threads keep their capabilities, and a step can fork from each of them.
2. **The check after the drop.** The launcher reads the sets of every thread again with `ReadCapabilitySets`, and refuses threads that differ. `CheckLauncherCapabilities` with no step user requires permitted, effective and ambient empty and `NoNewPrivs` 1. The check does not trust the drop: it is a defense-in-depth layer that does not rely on the return value of `capset`.
3. **The bounding set.** Not checked and not changed. A drop from the bounding set needs `CAP_SETPCAP`. So a non-root launcher with a full bounding set and no step user passes.
4. **The `copy` mode and the child.** Not changed.

## Layers (defense in depth)

| Layer | Guard | Hostile case | Removal test |
| --- | --- | --- | --- |
| Point of use: the drop | `capset` on one thread, then `execve` from it; any error gives `ExitSandbox`. | `capset` returns an error; `execve` gives capabilities back. | `TestDropWithoutStepUser`; `TestEachStepOfAPrivilegedLauncherHasNoCapability`; `TestASecondStartWithACapabilityEnds` |
| Boundary: `runner.CheckLauncherCapabilities` | No step user: permitted, effective and ambient empty, `NoNewPrivs` 1. | One bit in permitted, effective or ambient; `NoNewPrivs` 0; a full bounding set (passes). | `TestCheckLauncherCapabilities`, `TestARunWithNoStepUserRefusesACapability`, `TestARunWithNoStepUserRefusesASecondRead` |

## Risks

- A step that relies on a default capability of a root launcher, for example `CAP_DAC_OVERRIDE`, fails after this change. The guide says so.
- A root launcher cannot use a directory or a file that another user owns when the mode refuses user 0. `TestARootLauncherNeedsItsOwnDirectories` and the e2e test `TestRootLauncherRunsTheRealTools` show what fails.
- A launcher built with cgo stops at the start: `no_new_privs` on each thread gives `ENOTSUP`. The build test of `launcher-step-user` task 2.21 finds this before a release.

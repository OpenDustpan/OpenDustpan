---
version: 1
---

Issue: #4843.

## Why

**Persona: runner operator.** A runner operator runs a launcher with no step user. On main, a root launcher with no step user keeps its default capabilities, `CAP_DAC_OVERRIDE` included. A step inherits them through `execve` only when the launcher keeps them in the permitted, effective or ambient set. The operator wants a launcher with no step user to hold no capability.

The change `launcher-step-user` adds the capability rule in pkg/runner/capability.go for a launcher with a step user only. Its PR A must stay inert for a launcher with no step user. The drop for a launcher with no step user changes behavior, so it lands after PR B of `launcher-step-user`, as its own change (lead, 2026-12-07). Evidence (main at the time of this change):

- `git grep -n 'func CheckLauncherCapabilities' origin/main -- pkg/runner` gives no output. `launcher-step-user` task 3.10 adds it.
- `git grep -n 'Capset\|AllThreadsSyscall' origin/main -- '*.go'` gives no output.
- `grep -n 'x/sys' go.mod` gives `golang.org/x/sys v0.50.0 // indirect`.

## What Changes

- In `run` mode with no step user, the launcher sets its permitted, effective, inheritable and ambient sets to empty with `unix.Capset` on one thread, and starts its binary again from that thread with `execve`, before the session exchange. Each thread of the second start has the empty sets.
- Then it reads the sets again with `runner.ReadCapabilitySets`. `runner.CheckLauncherCapabilities` with no step user requires permitted, effective and ambient empty and `NoNewPrivs` 1. The bounding set is not checked. A drop from the bounding set needs `CAP_SETPCAP`. With an empty permitted set and `NoNewPrivs` 1, `execve` gives no capability.
- An error from the drop fails closed with `ExitSandbox`. The `CGO_ENABLED=0` build test stays in `launcher-step-user` (its task 2.21).
- A refusal ends the launcher with `ExitSandbox` before the session exchange, with the reason `the <set> set has the capability <bit>, and the launcher has no step user.` or `no_new_privs is not set.`
- `golang.org/x/sys` moves from an indirect to a direct requirement in go.mod for `unix.Capset`. No new module is added, so this is a lead call and not a new dependency (lead, 2026-12-06).
- The guide docs/guides/runner-step-user.md says that a launcher with no step user runs with no capabilities. A root launcher loses its defaults, `CAP_DAC_OVERRIDE` included, and a step that needs them fails.

## Depends on

- `launcher-step-user` PR A (task 3.10: pkg/runner/capability.go) and PR B are on main.

## Usability

- The launcher logs the reason of each refusal. The guide names the capabilities that a root launcher loses and what a step that needs them must do.

## ADR check

**ADR 134: The launcher contract.** Decision 5: each step runs with `PR_SET_NO_NEW_PRIVS`. This change keeps it and requires `NoNewPrivs` 1. Decision 11: "The default pod of ADR 136 drops all capabilities, so its steps run as the user of the launcher." This change drops the capabilities of the launcher process itself when it has no step user. It gives no capability. No conflict.

**ADR 414: The launcher sweeps the processes of a step with no cgroup.** "The launcher needs no capability other than those that ADR 134 decision 11 already gives for a separate step user." This change removes capabilities and adds none. No conflict.

rg used: `rg -l -i 'capabilit|CAP_DAC|no_new_privs' docs/adr` (run as `git grep`) gives 0134 and 0414.

## Open questions

Open questions: none. The lead decided on 2026-12-06 and 2026-12-07 that the drop is PR C of `launcher-step-user` and that it is this separate change.

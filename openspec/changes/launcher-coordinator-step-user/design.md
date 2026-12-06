## Context

`launcher-step-user` makes the launcher run each step as a step user, from the flags `--step-uid` and `--step-gid`. No coordinator sets them. The coordinators live in `OpenDustpan/dustpan-runner` (ADR 282 decision 4, owner). This change adds the shared parts in this repository: the spec field, the command line and two checks.

## Decisions

1. **One source in the spec.** `runner.SandboxSpec` gets `StepUID` and `StepGID`. Both zero means no step user. The coordinator fills them from its setting and builds `Args` with `launcher.Command` from the same value.
2. **A check of the setting.** `runner.CheckStepUser(iso, uid, gid)` accepts both zero. It accepts two non-zero values only for `firecracker` and `gvisor`. Else it returns `ErrInvalid` with the reason. The coordinator calls it at its start, before it joins (ADR 137 decision 1, owner: one isolation kind).
3. **The command line.** `launcher.Command` writes `--step-uid <uid> --step-gid <gid>` when `Args.StepUser` is not zero, with `strconv.FormatUint`. `launcher.Parse` of the result gives the same `Args`.
4. **A check at the point of use.** `launcher.CheckSandboxSpec(iso, spec)` parses `spec.Args` with `launcher.Parse`. The parsed step user must equal `StepUID` and `StepGID`. Then it calls `runner.CheckStepUser`. It lives in `pkg/launcher`, because `pkg/launcher` imports `pkg/runner`.
5. **The coordinator of the job proxy.** `runnerproxysvc.Coordinator.startSandbox` calls `launcher.CheckSandboxSpec(c.sandbox.Isolation(), spec)` before `Sandbox.Start`. A refusal gives `failStart` with `ReasonStartFailed`. No sandbox starts. The text of the cause stays in the returned error, as today.
6. **Exit codes.** No new exit code. A launcher that gets a bad step user still ends with `ExitUsage`. A launcher with no `CAP_SETUID` or `CAP_SETGID` still ends with `ExitSandbox`.

## Contract

```go
// pkg/runner/coordinator.go
type SandboxSpec struct {
	// ... existing fields
	StepUID uint32 // zero with StepGID zero: no step user
	StepGID uint32
}
func CheckStepUser(iso Isolation, uid, gid uint32) error // wraps ErrInvalid

// pkg/launcher/launcher.go
func Command(bin string, a *Args) []string // also writes --step-uid, --step-gid
func CheckSandboxSpec(iso runner.Isolation, spec *runner.SandboxSpec) error // wraps runner.ErrInvalid
```

The reasons of `CheckStepUser`, in strict STE:

- `a step user is for the isolation firecracker or gvisor only, not <isolation>.`
- `the step user must have a user and a group, and neither can be 0.`

The reason of `CheckSandboxSpec` for a mismatch: `the command line names the step user <uid>:<gid>, and the spec names <uid>:<gid>.`

## Layers (defense in depth)

| Layer | Guard | Hostile case | Removal test |
| --- | --- | --- | --- |
| Boundary: `runner.CheckStepUser` | Allowlist of isolation kinds; both values non-zero, or both zero. | `kubernetes` and `process` with `3000:3000`; an unknown kind; `0:3000`; `3000:0`. | `TestCheckStepUserRefuses` |
| Encode: `launcher.Command` | Writes both flags from one value, decimal only. | `Args.StepUser` of `4294967295:1` round trips; a zero value writes no flag. | `TestCommandWritesTheStepUser` |
| Point of use: `launcher.CheckSandboxSpec` | Parsed flags equal the spec; isolation allowed. | Spec `3000:3000` with flags `0:3000`; flags with no spec value; spec with no flags; `kubernetes`. | `TestCheckSandboxSpecRefuses` |
| Point of use: `runnerproxysvc` `startSandbox` | Calls the check before `Sandbox.Start`. | A spec with a mismatch, given straight to `Start` with a fake sandbox. | `TestCoordinatorRefusesAStepUserMismatch` |
| Launcher (`launcher-step-user`) | `Parse` and `newStepIdentity`. | Not changed here. | Tests of `launcher-step-user` |

Each removal test sends the hostile input straight to its layer and fails when the guard is removed. Each redundant check gets a comment that names the other layers it does not rely on.

## Risks

- Q1: until `dustpan-runner` fills `SandboxSpec`, no step runs as a step user in production.
- Q2: a gVisor adapter that gives no capability makes each claim end with `ExitSandbox`. That fails closed.

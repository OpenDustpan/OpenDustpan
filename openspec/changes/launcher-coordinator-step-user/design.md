## Context

`launcher-step-user` makes the launcher run each step as a step user, from the flags `--step-uid` and `--step-gid`. No coordinator sets them. The coordinators live in `OpenDustpan/dustpan-runner` (ADR 282 decision 4, owner). This change adds the shared parts in this repository: the spec field, the command line, two checks, the one definition of the capability set of the launcher, and the audit entry of a refusal (lead, 2026-12-06).

## Decisions

1. **One source in the spec.** `runner.SandboxSpec` gets `StepUID` and `StepGID`. Both zero means no step user. The coordinator fills them from its setting and builds `Args` with `launcher.Command` from the same value.
2. **A check of the setting.** `runner.CheckStepUser(iso, uid, gid)` accepts both zero. It accepts two non-zero values only for `firecracker` and `gvisor`. Else it returns `ErrInvalid` with the reason. The coordinator calls it at its start, before it joins (ADR 137 decision 1, owner: one isolation kind).
3. **The command line.** `launcher.Command` writes `--step-uid <uid> --step-gid <gid>` when `Args.StepUser` is not zero, with `strconv.FormatUint`. `launcher.Parse` of the result gives the same `Args`.
4. **A check at the point of use.** `launcher.CheckSandboxSpec(iso, spec)` parses `spec.Args` with `launcher.Parse`. The parsed step user must equal `StepUID` and `StepGID`. Then it calls `runner.CheckStepUser`. It lives in `pkg/launcher`, because `pkg/launcher` imports `pkg/runner`.
5. **The coordinator of the job proxy.** `runnerproxysvc.Coordinator.startSandbox` calls `launcher.CheckSandboxSpec(c.sandbox.Isolation(), spec)` before `Sandbox.Start`. A refusal gives `failStart` with `ReasonStartFailed`. No sandbox starts. The text of the cause stays in the returned error, as today. The error wraps `ErrClaimFailed` and the NEW `ErrStepUserRefused`.
6. **Exit codes.** No new exit code. A launcher that gets a bad step user still ends with `ExitUsage`. A launcher whose capability sets fail `runner.CheckLauncherCapabilities` ends with `ExitSandbox`.
7. **One capability set (lead, 2026-12-06).** `runner.StepUserCapabilities()` returns a new slice: `CAP_SETGID` (bit 6) and `CAP_SETUID` (bit 7). The lead first named `CAP_CHOWN` too, then removed it (lead, 2026-12-06). It is a function, not a variable, so no caller can change it. It is in `pkg/runner`, because `pkg/launcher` imports `pkg/runner` and `pkg/runner` imports no launcher package but `pkg/launcher/session`. `runner.CheckLauncherCapabilities(stepUser, sets)` takes the four sets as bit masks. With a step user, the bounding, permitted and effective sets must equal the set, and the ambient set must be empty. With no step user, all four sets must be empty. An extra capability is refused, not dropped: a drop from the bounding set needs `CAP_SETPCAP`, which the set does not hold. `launcher-step-user` calls the check in `newStepIdentity`, and a sandbox adapter of `dustpan-runner` gives exactly this set. `PR_SET_NO_NEW_PRIVS` stays part of the set; it is not added again, because the launcher sets it on main (`cmd/dustpan-launcher/harden_linux.go:29`).
8. **Each action as the step user runs in a child (lead, 2026-12-06).** The launcher does no action as the step user in its own process. Each such action runs in a short-lived child process with the step credential: a directory creation, a write into a directory of the step user, the read of the checkout, and the signal to the process group of a step at a timeout, a cancel or a lost claim. A file that the child makes has the step user as owner, so no `fchown` and no `CAP_CHOWN` are necessary. A group kill that fails, with `EPERM` or any other error, fails the step closed, and the step end records the reason. `launcher-step-user` and `launcher-helper-socket` implement it.
9. **The audit entry of a refusal (lead, 2026-12-06).** After a refusal with `ErrStepUserRefused`, the coordinator calls `Opener.Release(ctx, operation, protocol.ReleaseReasonStepUserRefused)`. That is `PathClaimRelease` with `ReleaseRequest.Reason` `step-user-refused`. The handler `releaseClaim` compares the reason with an allowlist. For `step-user-refused`, it appends one entry before `giveBack`: action `runner.EventClaimRefused` (`claim-refused`), the runner as the subject, outcome failure, and the change `reason` = `step-user-refused`. Any other reason text writes no entry and never reaches the audit log. An append error gives an error answer, and the claim is not released. The claim then ends with `ErrorClaimLost` after `runner.MaxSessionWait`.

## Contract

```go
// pkg/runner/coordinator.go
type SandboxSpec struct {
	// ... existing fields
	StepUID uint32 // zero with StepGID zero: no step user
	StepGID uint32
}
func CheckStepUser(iso Isolation, uid, gid uint32) error // wraps ErrInvalid

// pkg/runner/capability.go (NEW)
type Capability struct { Name string; Bit uint }
type CapabilitySets struct { Bounding, Permitted, Effective, Ambient uint64 }
func StepUserCapabilities() []Capability // CAP_SETGID, CAP_SETUID
func CheckLauncherCapabilities(stepUser bool, s CapabilitySets) error // wraps ErrInvalid

// pkg/runner/audit.go
const EventClaimRefused Event = "claim-refused"
// pkg/runner/protocol/protocol.go
const ReleaseReasonStepUserRefused = "step-user-refused"
// internal/runnerproxysvc/coordinator.go
var ErrStepUserRefused = errors.New("the step user of the claim was refused")
type Opener interface { /* existing */ Release(ctx context.Context, operation, reason string) error }

// pkg/launcher/launcher.go
func Command(bin string, a *Args) []string // also writes --step-uid, --step-gid
func CheckSandboxSpec(iso runner.Isolation, spec *runner.SandboxSpec) error // wraps runner.ErrInvalid
```

The reasons of `CheckStepUser`, in strict STE:

- `a step user is for the isolation firecracker or gvisor only, not <isolation>.`
- `the step user must have a user and a group, and neither can be 0.`

The reason of `CheckSandboxSpec` for a mismatch: `the command line names the step user <uid>:<gid>, and the spec names <uid>:<gid>.`

The reasons of `CheckLauncherCapabilities`:

- `capability <name> is missing from the <set> set.`
- `the <set> set has the capability <bit>, which is not in the step user capabilities.`
- `the <set> set has the capability <bit>, and the launcher has no step user.`

## Layers (defense in depth)

| Layer | Guard | Hostile case | Removal test |
| --- | --- | --- | --- |
| Boundary: `runner.CheckStepUser` | Allowlist of isolation kinds; both values non-zero, or both zero. | `kubernetes` and `process` with `3000:3000`; an unknown kind; `0:3000`; `3000:0`. | `TestCheckStepUserRefuses` |
| Encode: `launcher.Command` | Writes both flags from one value, decimal only. | `Args.StepUser` of `4294967295:1` round trips; a zero value writes no flag. | `TestCommandWritesTheStepUser` |
| Point of use: `launcher.CheckSandboxSpec` | Parsed flags equal the spec; isolation allowed. | Spec `3000:3000` with flags `0:3000`; flags with no spec value; spec with no flags; `kubernetes`. | `TestCheckSandboxSpecRefuses` |
| Point of use: `runnerproxysvc` `startSandbox` | Calls the check before `Sandbox.Start`. | A spec with a mismatch, given straight to `Start` with a fake sandbox. | `TestCoordinatorRefusesAStepUserMismatch` |
| Launcher (`launcher-step-user`, `launcher-helper-socket`): child with the step credential | Each action as the step user runs in a child; a failed group kill fails the step. | A kill that returns `EPERM`; a file made by the child. | Tests of those changes |
| Limit: `runner.CheckLauncherCapabilities` | Exactly the step user capabilities, or none. | Each set without each capability; an extra `CAP_SYS_ADMIN` (bit 21) in each set; a non-empty ambient set; any capability with no step user. | `TestCheckLauncherCapabilitiesRefuses` |
| Record: coordinator release | Releases with `step-user-refused` after a refusal. | A mismatch with a fake opener. | `TestCoordinatorReleasesARefusedStepUser` |
| Record: runner API `releaseClaim` | One audit entry for `step-user-refused`; no entry for other text. | The reason `step-user-refused`; a reason with CR and LF; an unknown reason; an audit store that fails. | `TestReleaseClaimAuditsAStepUserRefusal` |
| Launcher (`launcher-step-user`) | `Parse` and `newStepIdentity`. | Not changed here. | Tests of `launcher-step-user` |

Each removal test sends the hostile input straight to its layer and fails when the guard is removed. Each redundant check gets a comment that names the other layers it does not rely on.

## Risks

- Q1: until `dustpan-runner` fills `SandboxSpec`, no step runs as a step user in production.
- Q2: a sandbox adapter that gives a different set makes each claim end with `ExitSandbox`. That fails closed.
- Q2: a launcher with no step user that runs as UID 0 with capabilities, for example in a local test, now ends with `ExitSandbox`. No release shipped this, so no upgrade path is needed. Task 0.3 lists each e2e harness that starts the launcher this way.

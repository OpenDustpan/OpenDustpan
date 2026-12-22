## Context

`launcher-step-user` makes the launcher run each step as a step user, from the flags `--step-uid` and `--step-gid`. No coordinator sets them. The coordinators live in `OpenDustpan/dustpan-runner` (ADR 282 decision 4, owner). This change adds the shared parts in this repository: the spec field, the command line, two checks, the release of a refused claim and its audit entry, and the bound on refusals (lead, 2026-12-06).

## Decisions

1. **One source in the spec.** `runner.SandboxSpec` gets `StepUID` and `StepGID`. Both zero means no step user. The coordinator fills them from its setting and builds `Args` with `launcher.Command` from the same value.
2. **A check of the setting.** `runner.CheckStepUser(iso, uid, gid)` accepts both zero. It accepts two values from 1 to 4294967294 only for `firecracker` and `gvisor`. 4294967295 is refused, as `launcher.Parse` of `launcher-step-user` refuses it (rev2 of #4817, lead, 2026-12-06). Else it returns `ErrInvalid` with the reason. The coordinator calls it at its start, before it joins (ADR 137 decision 1, owner: one isolation kind).
3. **The command line.** `launcher.Command` writes `--step-uid <uid> --step-gid <gid>` when `Args.StepUser` is not nil, with `strconv.FormatUint`. `launcher.Parse` of the result gives the same `Args`.
4. **A check at the point of use.** `launcher.CheckSandboxSpec(iso, spec)` parses `spec.Args` with `launcher.Parse`. The parsed step user must equal `StepUID` and `StepGID`. Then it calls `runner.CheckStepUser`. It lives in `pkg/launcher`, because `pkg/launcher` imports `pkg/runner`.
5. **The checks come first in `Start` (lead, 2026-12-06).** `runnerproxysvc.Coordinator.Start` checks `Log`. Then it calls `runner.CheckStepUser(c.sandbox.Isolation(), spec.StepUID, spec.StepGID)` and `launcher.CheckSandboxSpec(c.sandbox.Isolation(), spec)`, before `Opener.Open`, before the job proxy starts and before `Sandbox.Start`. A refusal gives `failStart` with `ReasonStartFailed`. No proxy session opens, no proxy starts and no sandbox starts. The error wraps `ErrClaimFailed` and the NEW `ErrStepUserRefused`.
6. **Exit codes.** No new exit code. A launcher that gets a bad step user ends with `ExitUsage`. A launcher whose capability sets fail the rule of `launcher-step-user` ends with `ExitSandbox`. When `Phase.Wait` gets an exit code with `launcher.DispositionFor(code) == DispositionRelease`, the coordinator releases the claim with the reason `launcher-exit` and that exit code (lead, 2026-12-06).
7. **The capability rule is in `launcher-step-user` (B6, B7, lead, 2026-12-06).** `launcher-step-user` (PR #4817) defines `runner.CheckLauncherCapabilities`, the reader of `/proc/self/status` and the call in the mode `run`. This change does not define them. The rule, for reference: with no step user, the launcher drops its permitted, effective and ambient sets to empty with `capset`, reads them again, and requires all three empty and `NoNewPrivs` 1. With a step user, the permitted and effective sets hold exactly `CAP_SETUID` and `CAP_SETGID`, the ambient set is empty, and `NoNewPrivs` is 1. The bounding set is not checked in either case. If this text and #4817 differ, #4817 is correct. This change uses only the exit code `ExitSandbox` of that rule.
8. **Actions as the step user (lead, 2026-12-06).** Each action as the step user runs in a short-lived child process. `launcher-step-user` (its decisions 6 and 14, task 3.8) and `launcher-helper-socket` (PR #4821) hold this rule. Both have no `fchown` and no `CAP_CHOWN`. This change only refers to the rule.
9. **The release of a refused claim (rev2, lead, 2026-12-06).**
   - After a refusal with `ErrStepUserRefused`, the coordinator calls `Opener.Release(ctx, operation, protocol.ReleaseRequest{Reason: "step-user-refused"})`. After a launcher exit of `DispositionRelease`, it sends `Reason: "launcher-exit"` and `ExitCode`.
   - The handler `releaseClaim` checks the request with an allowlist. `step-user-refused` has no exit code. `launcher-exit` has an exit code of `DispositionRelease`: 64, 65, 66 or 67. Another exit code, or an exit code with another reason, gives 400 `invalid` and no release. Another reason text keeps the release of today with no entry. (Main changed this later: another reason writes the entry `claim-released`, and a reason with a character that is not printable gets 400 `invalid`.)
   - For the two reasons, the handler first calls `giveBack`. Then it appends one entry: action `runner.EventClaimRefused` (`claim-refused`), the runner as the subject, outcome denied, and the changes `reason`, `exitCode` and `release` (`released`, `failed` or `phase-failed`). An append error gives an error answer and one log line. The release stays.
   - The release of a job phase with one of the two reasons adds 1 to `job.Phase.Refusals` in the transaction of the release. When the count reaches 3, the same transaction fails the phase with the reason `the runner refused this phase 3 times.`, and `release` is `phase-failed`. A sweep claim has no step user, so the handler refuses the two reasons for it with 400 `invalid`.
   - If the release fails, the coordinator logs one line with the message `the release of the claim failed, and the claim ends when its lease expires` and the attributes `operation` and `reason`, and the returned error wraps `ErrReleaseFailed`. The coordinator has no renewal of its own: the runner that renews the claim stops on that error. The claim ends at the expiry of its lease. The next poll takes the operation over, and the store adds 1 to `durable.Operation.Expiries`. That counter and the log line are the record. No session opened, so `runner.MaxSessionWait` does not apply.
10. **`job.Claimer.Release` takes a reason** (lead-approved 2026-12-07). Today `job.Claimer.Release(ctx, c PhaseClaim)` (pkg/job/executor.go) does not know why the runner gives the phase back, so `DurableClaimer.Release` cannot count a refusal. The method becomes `Release(ctx context.Context, c PhaseClaim, reason ReleaseReason) error`. pkg/job defines `ReleaseReason` with three values: `ReleaseGiveBack` (`give-back`), `ReleaseStepUserRefused` (`step-user-refused`) and `ReleaseLauncherExit` (`launcher-exit`). pkg/job does not import pkg/runner/protocol, so the handler maps the wire value to the job value.
   - `releaseClaim` maps `protocol.ReleaseReasonStepUserRefused` to `job.ReleaseStepUserRefused`, `protocol.ReleaseReasonLauncherExit` to `job.ReleaseLauncherExit`, and each other reason text that the allowlist lets through to `job.ReleaseGiveBack`. `giveBack` gets the job reason as a new argument. The release in `claimPhase` after a failed `RecordClaim` (internal/api/runnerapi/protocol.go) sends `job.ReleaseGiveBack`. The sweep path (`runner.SweepClaimer.Release`) does not change, because the handler refuses the two refusal reasons for a sweep claim.
   - `DurableClaimer.Release` adds 1 to `Phase.Refusals` only for `ReleaseStepUserRefused` and `ReleaseLauncherExit`, in the transaction of the release. When the new count is 3, the same transaction fails the phase with the reason of decision 9. `ReleaseGiveBack` does not change the count. An unknown value returns `ErrInvalid` and releases nothing (fail closed). Defense in depth: the handler allowlist refuses an unknown reason too; this check stays so that a new caller cannot skip it.
   - The callers and the fakes that change: internal/api/runnerapi/protocol.go (`claimPhase`, `giveBack`, `releaseClaim`); the fake `opsClaimer.Release` in internal/api/runnerapi/helpers_test.go and in internal/api/runnerpools/helpers_test.go; the conformance suite calls in pkg/job/jobtest/claimer.go, pkg/job/jobtest/claims.go, pkg/job/jobtest/endclaim.go and pkg/job/jobtest/recorder_fault_test.go, which send `job.ReleaseGiveBack`. The conformance suite gets new rows for the count (task 1.7). (lead-approved 2026-12-07)
11. **The runner protocol stays out of `openapi.json`.** The lead option was to add the runner protocol routes to `internal/api/apidesc/openapi.json`. The code and the decisions show that this is wrong: the description covers only the routes under `/api/dustpan/v1` (`apidesc.Prefix`). `Operations` of internal/api/runnerapi/operations.go says that the runner protocol is outside the prefix by design. docs/reference/api-description.md says that the description does not cover the runner protocol. ADR 210 decision 2 keeps a protocol endpoint that a runner stores outside `/api/dustpan/v1`, and ADR 264 decision 1 limits the description to the tool-neutral REST API. Also, `make generate` does not write `openapi.json`: it runs `sqlc generate` and the client generator on the checked-in file. The writer of the file is `go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`. So this change does not change `openapi.json`. The new fields and reasons of `POST /runner/v1/claims/{operation}/release` are in docs/reference/runner-api.md (task 4.3). The check is that `go test ./pkg/dustpan -run TestAPIDescriptionGolden` passes with no update flag and `git diff --exit-code internal/api/apidesc/openapi.json` reports nothing. A description of the runner protocol is a later, separate change. (lead-approved 2026-12-07)

## Contract

```go
// pkg/runner/coordinator.go
type SandboxSpec struct {
	// ... existing fields
	StepUID uint32 // zero with StepGID zero: no step user
	StepGID uint32
}
const MaxStepID = 4294967294
func CheckStepUser(iso Isolation, uid, gid uint32) error // wraps ErrInvalid

// pkg/runner/audit.go
const EventClaimRefused Event = "claim-refused"
// pkg/runner/protocol/protocol.go
const (
	ReleaseReasonStepUserRefused = "step-user-refused"
	ReleaseReasonLauncherExit    = "launcher-exit"
)
type ReleaseRequest struct {
	Reason   string `json:"reason"`
	ExitCode *int   `json:"exitCode,omitempty"` // only with launcher-exit
}
// pkg/job/job.go
type Phase struct {
	// ... existing fields
	Refusals int // releases with a refusal reason; 3 fails the phase
}
// internal/runnerproxysvc/coordinator.go
var ErrStepUserRefused = errors.New("the step user of the claim was refused")
// ErrReleaseFailed wraps the error of a release that failed. The runner stops its renewal on it.
var ErrReleaseFailed = errors.New("the release of the claim failed")
// Outcome.Released is true when Phase.Wait gave the claim back. Coordinator.WithLogger sets the logger of the failed-release line.
type Opener interface { /* existing */ Release(ctx context.Context, operation string, r protocol.ReleaseRequest) error }
// pkg/job/executor.go
type ReleaseReason string
const (
	ReleaseGiveBack        ReleaseReason = "give-back"
	ReleaseStepUserRefused ReleaseReason = "step-user-refused"
	ReleaseLauncherExit    ReleaseReason = "launcher-exit"
)
// Claimer: Release(ctx context.Context, c PhaseClaim, reason ReleaseReason) error
// An unknown reason returns ErrInvalid. The two refusal reasons add 1 to Phase.Refusals.

// pkg/launcher/launcher.go
func Command(bin string, a *Args) []string // also writes --step-uid, --step-gid
func CheckSandboxSpec(iso runner.Isolation, spec *runner.SandboxSpec) error // wraps runner.ErrInvalid
```

`runner.CheckLauncherCapabilities`, `runner.CapabilitySets` and the reader of `/proc/self/status` are in `launcher-step-user`. This change does not define them.

The reasons of `CheckStepUser`, in strict STE:

- `a step user is for the isolation firecracker or gvisor only, not <isolation>.`
- `the step user must have a user and a group, and neither can be 0.`
- `the step user must have a user and a group of at most 4294967294.`

The reason of `CheckSandboxSpec` for a mismatch: `the command line names the step user <uid>:<gid>, and the spec names <uid>:<gid>.`

The capability reasons are in `launcher-step-user`. One text is the same in both changes: `capability <name> is missing from the effective set.`

## Layers (defense in depth)

| Layer | Guard | Hostile case | Removal test | Denial record |
| --- | --- | --- | --- | --- |
| Boundary: `runner.CheckStepUser` | Allowlist of isolation kinds; both values from 1 to 4294967294, or both zero. | `kubernetes` and `process` with `3000:3000`; an unknown kind; `0:3000`; `3000:0`; `4294967295:1`. | `TestCheckStepUserRefuses` | `TestCoordinatorReleasesARefusedStepUser`, `TestReleaseClaimAuditsARefusal` |
| Encode: `launcher.Command` | Writes both flags from one value, decimal only. | `4294967294:1` round trips; `4294967295:1` gives `ErrUsage` from `Parse`; a nil value writes no flag. | `TestCommandWritesTheStepUser` | Not a guard of a request |
| Point of use: `launcher.CheckSandboxSpec` | Parsed flags equal the spec; isolation allowed. | Spec `3000:3000` with flags `0:3000`; flags with no spec value; spec with no flags; `kubernetes`. | `TestCheckSandboxSpecRefuses` | `TestCoordinatorReleasesARefusedStepUser`, `TestReleaseClaimAuditsARefusal` |
| Point of use: `runnerproxysvc` `Start` | Calls both checks before `Open`, the proxy and `Sandbox.Start`. | A spec with a mismatch, given straight to `Start` with a fake opener and a fake sandbox. | `TestCoordinatorRefusesAStepUserMismatch` | The blocked line `start-failed` |
| Launcher (`launcher-step-user`) | `Parse`, `newStepIdentity`, the capability rule, the child. | Not changed here. | Tests of `launcher-step-user` | Tests of `launcher-step-user` |
| Record: coordinator release | Releases with `step-user-refused`, or `launcher-exit` and the exit code; a failed release stops the renewal and logs. | A mismatch with a fake opener; `ExitSandbox` from a fake handle; an opener that fails. | `TestCoordinatorReleasesARefusedStepUser` | The log message of decision 9 |
| Record: runner API `releaseClaim` | Allowlist of reasons and exit codes; release first, then one entry with outcome denied. | Each reason; CR and LF in the reason; exit code 0, 1 and 68; an exit code with `step-user-refused`; an audit store that fails; a release that fails. | `TestReleaseClaimAuditsARefusal` | The same test reads the entry |
| Limit: the bound on refusals | The third refusal fails the phase in the transaction of the release. | 3 releases of one phase; 2 releases, then a claim; a sweep claim. | `TestReleaseClaimFailsThePhaseAfterThreeRefusals` | The entry with `release` `phase-failed` |

Each removal test sends the hostile input straight to its layer and fails when the guard is removed. Each redundant check gets a comment that names the other layers it does not rely on.

## Risks

- Q1: until `dustpan-runner` fills `SandboxSpec`, no step runs as a step user in production.
- A sandbox adapter that gives a different capability set makes each claim end with `ExitSandbox`. That fails closed. The third such claim fails the phase, so the job does not loop.
- `capset` on all threads (`syscall.AllThreadsSyscall`) fails when cgo is on. So the launcher is built with `CGO_ENABLED=0`, and a test or a build check enforces it. `launcher-step-user` (PR #4817) owns that check. This change refers to it.
- The no-step-user drop of `launcher-step-user` changes the harnesses that start the launcher in the mode `run`. Task 0.3 lists them.
- e2e: no CI job has gVisor or a host that can give `CAP_SETUID` and `CAP_SETGID` to the launcher (`.github/workflows/ci.yml` jobs `e2e-shard`, `e2e`, `e2e-journal`, `upgrade-test`; `.github/workflows/e2e-nightly.yml` job `e2e-binary`). So the e2e step with a step user skips with the reason. That is a known limit. Unit tests cover the same checks (task 1.8).

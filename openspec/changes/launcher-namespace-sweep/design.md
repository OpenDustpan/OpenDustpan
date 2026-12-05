## Context

The launcher ends a step with `SIGKILL` to the process group of the step (ADR 134 decisions 5 and 9). A process that calls `setsid()` or `setpgid()` leaves the group, and the group kill misses it. ADR 414 (owner, 2026-12-05) rejects per-step cgroups, because they need a privileged pod. It decides a sweep with no privilege: the namespace sweep when the launcher is PID 1, the subreaper when it is not, and the process-group kill as the fallback. The launcher records its mode.

## Lead calls (lead, 2026-12-05)

These calls are the lead's, not the owner's words. ADR 414 leaves them to this change.

- S1: on Linux, a failed `prctl(PR_SET_CHILD_SUBREAPER)` refuses the step, with a failure record and an entry in the step audit. Linux has no fallback mode. Mode `process-group` is only for a platform with no subreaper (macOS), and the launcher records it there.
- S2: a survivor of the sweep, for example after `EPERM`, fails the phase.
- S3: the failure record names the bound that stopped the sweep, rounds or time. No next step runs after a failed sweep.
- The mode values are `pid1`, `subreaper` and `process-group`. The field is `StepEnd.cleanupMode`, after the struct-field preflight of `job.StepRecord`. The server refuses an empty or unknown value with 400 and the audit entry `runner.step.end-refused`. `comm` is cut to 15 bytes with control characters escaped. The guide is `docs/guides/step-process-cleanup.md`.
- The "step record" of ADR 414 is `job.StepRecord`.
- The `pid1` tests are e2e steps: the launcher runs as PID 1 in a container, with `docker run`, no privilege and all capabilities dropped. They do not use `unshare`. The unit tests cover mode `subreaper`. No test skips.

Kernel facts that the design uses (man-pages 6.19):

- kill(2): "If pid equals -1, then sig is sent to every process for which the calling process has permission to send signals, except for process 1 (init)". Also: "on Linux the call kill(-1,sig) does not signal the calling process". The call fails with `EPERM` only when the caller "does not have permission to send the signal to any of the target processes".
- pid_namespaces(7): a process "can see (e.g., send signals with kill(2) ...) only processes contained in its own PID namespace and in descendants of that namespace". When the init process of a namespace ends, "the kernel terminates all of the processes in the namespace via a SIGKILL signal".
- pid_namespaces(7): "Only signals for which the "init" process has established a signal handler can be sent to the "init" process by other members of the PID namespace."
- PR_SET_CHILD_SUBREAPER(2const): an orphan is "reparented to the nearest still living ancestor subreaper". The flag is "not inherited by children created by fork(2) and clone(2)". It needs no privilege.

## Decisions

1. The launcher selects its cleanup mode one time, at its start, before the first step. The order is: `pid1` when `getpid()` is 1; else `subreaper` when `prctl(PR_SET_CHILD_SUBREAPER, 1)` succeeds. On Linux, a failed call refuses the first step: the launcher writes `RecordSweepFailure` with the reason `subreaper`, finishes the phase as failed and starts no step. A build for a system other than Linux has no subreaper and always gets `process-group`.
2. The mode does not change during the run. Each step uses the mode of the start.
3. The sweep runs after the process-group kill of the step and before the wait for the output pipe. So an escapee that holds the pipe cannot delay the end of the step by `pumpWait`.
4. Mode `pid1`: one round is `kill(-1, SIGKILL)`, then the reap of each zombie child with its record. The rounds repeat until the launcher has no child and `kill(-1, 0)` gives `ESRCH`. A walk of `/proc` then checks that no process other than the launcher stays.
5. Mode `subreaper`: one round sends `SIGKILL` to each process whose parent is the launcher, then reaps each zombie child with its record. The rounds repeat until the launcher has no child. Escapees of the step become children of the launcher, so the next round reaches them.
6. Mode `process-group`, only on a platform with no subreaper: no sweep beyond the existing group kill. Each step log gets the record that a process that leaves the process group can stay.
7. The bound: at most 64 rounds and at most 5 seconds for one sweep. At the bound, or when a process stays, the sweep fails closed (see Failure modes). The failure record names the bound: `cap-rounds` or `cap-time`.
8. The record of a killed process holds its process ID and its `comm` name only. The launcher reads `comm` from `/proc/<pid>/comm` of the zombie, before the reap. It never reads `environ` or `cmdline`.
9. A failed sweep finishes the phase as failed, with the message `step <name>: the process sweep left <n> processes`, `step <name>: the process sweep stopped at its cap of 64 rounds` or `step <name>: the process sweep stopped at its cap of 5 seconds after <n> rounds`. The launcher starts no next step and ends with exit code 0, because the server has the outcome (ADR 134 decision 10). The runner then deletes the Job or the sandbox. In mode `pid1`, the end of the launcher also ends every process of the namespace.
10. The step end carries the mode (`protocol.StepEnd.CleanupMode`). The server checks it on an allowlist, stores it in `job.StepRecord.CleanupMode`, and the jobs API shows it as `cleanupMode`.

## Structure

The structure that makes the bug class "the launcher sends `kill(-1)` outside its own namespace" impossible:

- The unexported interface `sweeper` in the NEW file `pkg/launcher/run/sweep.go` has one method, `sweep(ctx) (sweepResult, error)`, and one method `mode() protocol.CleanupMode`.
- The unexported type `pid1Sweeper` is the only code that calls `kill(-1, ...)`. Only its constructor `newPID1Sweeper(sys procSys)` can make it. The constructor returns `errNotPID1` when `sys.getpid()` is not 1.
- The unexported function `selectSweeper(sys procSys) sweeper` is the only caller of the three constructors. `run.Run` calls it one time, before the first step, and keeps the result in the unexported field `phaseRun.sweeper`.
- The unexported interface `procSys` holds the system calls of the sweep: `getpid`, `kill`, `wait4`, `setChildSubreaper`, and the read of `/proc` through an `*os.Root`. The Linux implementation is in the NEW file `pkg/launcher/run/sweep_linux.go`. The other implementation is in the NEW file `pkg/launcher/run/sweep_other.go` (`//go:build !linux`), and its `setChildSubreaper` returns `errNoSubreaper`. Only `errNoSubreaper` selects mode `process-group`. Any other error of `setChildSubreaper` gives `errSubreaperRefused`, and `run.Run` refuses the first step. Tests give a fake `procSys`, so each layer gets a hostile test without a real namespace.
- `PR_SET_CHILD_SUBREAPER` is the local constant 36 in `sweep_linux.go`, like (read only) `cmd/dustpan-launcher/harden_linux.go`. The `syscall` package does not define it for `amd64`, and the launcher links only the standard library.

A rewrite of many call sites is not needed. The new field of `job.StepRecord` gets a mechanical preflight first, with the fixer `tools/fillfield` of the spec compiler, run with `go fix -fixtool`.

## Contract

Runner protocol (`pkg/runner/protocol/protocol.go`):

```go
// CleanupMode is how the launcher ends the processes that a step leaves.
type CleanupMode string

const (
	CleanupPID1         CleanupMode = "pid1"
	CleanupSubreaper    CleanupMode = "subreaper"
	CleanupProcessGroup CleanupMode = "process-group"
)

type StepEnd struct {
	// ... existing fields ...
	CleanupMode CleanupMode `json:"cleanupMode"`
}
```

Job domain (`pkg/job/step.go`):

```go
type CleanupMode string // values as in the protocol

// ParseCleanupMode returns ErrInvalid for a value that is not
// "pid1", "subreaper" or "process-group", also for "".
func ParseCleanupMode(s string) (CleanupMode, error)

type StepRecord struct {
	// ... existing fields ...
	CleanupMode CleanupMode
}
```

Launcher audit (`pkg/launcher/run`, the interface `StepAudit` of `130-138-launcher-steps-execution`), two NEW methods:

```go
type SweepKill struct {
	PID  int
	Comm string // at most 15 bytes, control characters escaped
}

RecordSweepKill(ctx context.Context, claim, step string, kill SweepKill) error
RecordSweepFailure(ctx context.Context, claim, step, reason string) error
```

Runner API, `POST /runner/v1/...` step end (`internal/api/runnerapi/session.go`): the request JSON gets `"cleanupMode": "pid1" | "subreaper" | "process-group"`. An empty or unknown value gives status 400, error code `invalid`, and the audit entry `runner.step.end-refused` with outcome denied. The authorization is the handoff token of the claim, as today.

Jobs API, `GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}` (`internal/api/jobs/serve.go`): each `JobStepRecord` gets `"cleanupMode": string`, one of the three values. No other field, status code, paging or ETag changes. The jobs API is not a tool-compatible API, so the field can be added before 1.0 (ADR 73).

Stored schema: none. The step records are in the JSON body of the job (`internal/store/jobstore/body.go`). The body gets the key `cleanupMode`. No table or column changes.

Exit codes: none new. A failed sweep ends with 0 after the server has the outcome.

Launcher log lines (exact, strict STE):

- At the start: `cleanup mode pid1: the launcher ends every process of its namespace after each step.`
- At the start: `cleanup mode subreaper: a process of a step can stay after a crash of the launcher.`
- At the start: `cleanup mode process-group: a process that leaves the process group of the step can stay.`
- For each kill: `the process sweep ended process <pid> (<comm>).`
- At a failure: `the process sweep left <n> processes.`, `the process sweep stopped at its cap of 64 rounds.` or `the process sweep stopped at its cap of 5 seconds after <n> rounds.`
- At a refused start on Linux: `the launcher could not set the child subreaper flag: <error>.`

## Risks

- A tool that starts a daemon on purpose loses it at the end of the step. This is the intent of ADR 414.
- A crash of the launcher in mode `subreaper` can leave processes on a host. Mode `process-group` runs no step, because the mode `run` is Linux only. Only mode `pid1` has the kernel kill.
- A future helper process of the launcher would be killed by `kill(-1)`. Task 1.8 guards this.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | Accept a `/proc` entry only when its name is a decimal number above 0 that fits an `int`. Cut `comm` to 15 bytes and escape control characters before it goes to a record. | A fake `/proc` with entries `self`, `0`, `-1`, `99999999999999999999` and a `comm` with a newline and an escape sequence: none is a target, and the record holds the escaped text. |
| encode or contain | Only `pid1Sweeper` calls `kill(-1)`. Its constructor needs `getpid() == 1`, and its sweep checks `getpid() == 1` again at the call. `/proc` is read through `os.Root`. | A fake `procSys` with `getpid() == 4242` given straight to `pid1Sweeper.sweep`: no `kill(-1)` call, and the error `errNotPID1`. |
| limit | At most 64 rounds and 5 seconds for one sweep. The failure record names the bound. | A fake `procSys` that adds a new child after each round: the sweep stops at round 64 with `errSweepCap` and the reason `cap-rounds`. A fake clock that passes 5 seconds in round 3: the reason is `cap-time`. |
| authorize at point of use | Mode `subreaper` sends `SIGKILL` to a process ID only when `/proc/<pid>/stat` names the launcher as its parent. Mode `pid1` checks that `/proc/self` resolves to `1`, so the `/proc` mount is the one of its own namespace. | A fake `/proc` where process 77 has another parent: no kill of 77. A fake `/proc` where `self` is `4242` in mode `pid1`: the verification fails closed. |
| fail closed | A survivor, an error other than `ESRCH`, or the cap: write `RecordSweepFailure`, finish the phase as failed, start no next step. On Linux, a failed subreaper call refuses the first step. | A fake `procSys` whose `kill` gives `EPERM` and whose `/proc` keeps process 77: the phase fails, the next step does not start, and the audit has one failure record. A fake `procSys` with `getpid() == 4242` whose `setChildSubreaper` gives `EINVAL`: no step starts, and the audit has one failure record with the reason `subreaper`. |

Each guard has a comment when it repeats another layer, for example: "Defense in depth: the constructor checks the process ID too; this check stays so that a new caller cannot skip it."

## Diagrams

```text
step ends (exit, timeout, cancel, claim lost)
  -> killGroup(pgid, SIGKILL)            existing
  -> sweeper.sweep()                      NEW
       pid1:       kill(-1) -> reap+record -> repeat (cap) -> /proc check
       subreaper:  kill children -> reap+record -> repeat (cap)
       group:      record "can stay"
  -> wait for the output pipe (pumpWait)  existing
  -> step end with cleanupMode            NEW field
  -> next step, or finish failed on a sweep failure
```

## Quality attributes

| Attribute | Target | Unit | Scope |
| --- | --- | --- | --- |
| sweep time when the step left no process | 50 | ms | per step |
| sweep bound | 5 | s | per step |
| sweep rounds bound | 64 | rounds | per step |

## Threat model

| Boundary | STRIDE | Threat | Layer | Guard | Hostile test |
| --- | --- | --- | --- | --- | --- |
| Step to launcher | D | A step kills or signals the helpers of the launcher. The helpers are goroutines of the launcher process. As PID 1, the launcher gets only the signals that it handles; `SIGKILL` and `SIGSTOP` from a step do not arrive. | encode or contain | The launcher starts no process of its own other than the command of a step, so `kill(-1)` spares every helper. `SIGTERM` or `SIGINT` from a step only stops the phase, with a record. | `TestLauncherStartsNoHelperProcess`: an `ast` scan of `pkg/launcher` and `cmd/dustpan-launcher` finds `exec.Cmd` only in `command.go` and `step.go`. The e2e step `TestLauncherPID1StopOnStepSignalIsRecorded`: a step that sends `SIGTERM` to process 1 ends the phase with a record. |
| Step to launcher | T | PID reuse during the walk of `/proc`: the launcher kills or records a process that is not the one it read. | authorize at point of use | Mode `pid1` kills by `kill(-1)`, not by process ID, so every process except the launcher is a target. Records come from zombie children before the reap; only the launcher can reap them, so their process ID cannot be reused. Mode `subreaper` kills only a process whose parent is the launcher. | `TestSweepRecordsTheZombieBeforeTheReap`: a fake `procSys` that reuses process ID 77 after the reap; the record names the first `comm`. `TestSubreaperSkipsAProcessOfAnotherParent`. |
| Step to launcher | D | A step floods forks during the sweep, so the namespace is never empty. | limit | Repeat until the namespace or the child set is empty, at most 64 rounds and 5 seconds. At the cap, `RecordSweepFailure` and a failed phase. | `TestSweepStopsAtItsCap`: a fake that adds a child after each round; the sweep stops at round 64, records `cap-rounds` and fails the phase. `TestSweepStopsAtItsTimeCap`: a fake clock; the record is `cap-time`. `TestSweepFailureStartsNoNextStep`: a phase of two steps; after the failed sweep of step 1, the command of step 2 never starts. Removal test: without the cap, the test times out. |
| Step to host | E | A launcher that is not PID 1 sends `kill(-1)` and kills every process of its user on the host. | encode or contain | `kill(-1)` only in `pid1Sweeper`; the constructor and the call check `getpid() == 1`. | `TestPID1SweeperRefusesAnotherPID` (fake `getpid() == 4242`, no `kill(-1)` call). Removal test: without the check at the call, the fake records a `kill(-1)`. |
| Step to launcher | T | A step writes control characters into its `comm` name to forge lines in the log. | boundary check | Cut `comm` to 15 bytes and escape control characters. The log handler escapes hidden runes too. | `TestSweepRecordEscapesComm`: `comm` `x\ndustpan-launcher: ok` gives one escaped record line. |
| Step to launcher | E | A process of another user survives `kill(-1)` with `EPERM`. | fail closed | The `/proc` check finds it. The phase fails, no next step runs, and mode `pid1` ends the namespace. | `TestSweepFailsClosedOnASurvivor`. |
| Host to launcher | T | The subreaper call fails on Linux, for example under a seccomp profile, so escapees of a step go past the launcher. | fail closed | No fallback on Linux: the launcher refuses the first step and fails the phase. | `TestSelectSweeperRefusesAFailedSubreaperCall`: a fake `setChildSubreaper` that gives `EINVAL`; no step starts and the audit has one failure record. Removal test: without the refusal, the row gets mode `process-group`. |
| Step to launcher | T | A step sets its own subreaper flag, so its orphans do not reach the launcher. | encode or contain | When the step's subreaper dies in the next round, its children move up to the launcher. Mode `pid1` uses `kill(-1)`, which does not depend on the parent. | `TestSubreaperSweepsANestedSubreaper` with the real kernel on Linux. |
| Launcher to server | T | A launcher sends a false or empty cleanup mode. | boundary check | The server accepts only `pid1`, `subreaper` and `process-group` (`job.ParseCleanupMode`). | `TestStepEndRefusesAnUnknownCleanupMode` in `internal/api/runnerapi/session_hostile_test.go`, with the audit entry `runner.step.end-refused`. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Select mode | `prctl(PR_SET_CHILD_SUBREAPER)` fails on Linux. | None. | The first step is refused. Phase failed, failure record with the reason `subreaper`, no step runs. |
| Sweep | A process stays after `kill(-1)` (`EPERM`). | Rounds up to the cap. | Phase failed, no next step. Mode `pid1`: the launcher ends, and the kernel ends the namespace. |
| Sweep | The cap of 64 rounds or 5 seconds. | None. | Phase failed, no next step, record of the bound that stopped the sweep (`cap-rounds` or `cap-time`). |
| Sweep | `/proc` cannot be read, or `/proc/self` is not `1` in mode `pid1`. | None. | Phase failed, record of the failure. |
| Launcher | The launcher crashes in mode `pid1`. | None. | The kernel ends every process of the namespace. The claim follows the rule of a lost claim. |
| Launcher | The launcher crashes in mode `subreaper`. | The restart cleanup of the step state ends the process group of the step. | An escapee can stay. The guide says so. |
| Report | The step end with `cleanupMode` fails. | The existing retry of the step end. | As today. |

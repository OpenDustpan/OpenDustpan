## Context

The launcher ends a step with `SIGKILL` to the process group of the step (ADR 134 decisions 5 and 9). A process that calls `setsid()` or `setpgid()` leaves the group, and the group kill misses it. ADR 414 (owner, 2026-12-05) rejects per-step cgroups, because they need a privileged pod. It decides a sweep with no privilege: the namespace sweep when the launcher is PID 1, the subreaper when it is not, and the process-group kill as the fallback. The launcher records its mode.

## Lead calls (lead, 2026-12-05)

These calls are the lead's, not the owner's words. ADR 414 leaves them to this change.

- S1: on Linux, a failed `prctl(PR_SET_CHILD_SUBREAPER)` refuses the step, with a failure record and an entry in the step audit. Linux has no fallback mode. Mode `process-group` is only for a platform with no subreaper (macOS), and the launcher records it there.
- S2: a survivor of the sweep, for example after `EPERM`, fails the phase.
- S3: the failure record names the bound that stopped the sweep, rounds or time. No next step runs after a failed sweep.
- The mode values are `pid1`, `subreaper` and `process-group`. The field is `StepEnd.cleanupMode`, after the struct-field preflight of `job.StepRecord`. The server refuses an empty or unknown value with 400 and the audit entry `runner.step.end-refused`. `comm` is cut to 15 bytes with control characters escaped. The guide is `docs/guides/step-process-cleanup.md`.
- The "step record" of ADR 414 is `job.StepRecord`.
- B1: with a separate step user, the sweep helper does the kill of the step user. It is the launcher binary, started as the step user. The launcher gets no `CAP_KILL`. The proof is a new scan of `/proc`, under the bound, and it fails closed.
- N1: an explicit `getpid() == 1` check comes before `kill(-1)`. Mode `subreaper` walks `/proc` and never calls `kill(-1)`.
- N2: the launcher reaps each orphan. The scan does not count a zombie that the launcher reaped.
- N3: the walk opens each target with `pidfd_open`, checks its start time in `/proc/<pid>/stat`, then signals it with `pidfd_send_signal`.
- N4: on Linux, a failed `prctl` refuses the step. The group kill runs first in every mode.
- The audit condition: the step end carries the reason of a failed sweep or a refused start (`sweepFailure`). The server stores it in the audit entry `runner.step.sweep-failed`.
- The `pid1` tests are e2e steps: the launcher runs as PID 1 in a container, with `docker run`, no privilege and all capabilities dropped. They do not use `unshare`. The unit tests cover mode `subreaper`. No test skips. The image is e2e/testdata/launcher-pid1/Dockerfile (`FROM scratch`, the static launcher and the static step helper). The steps have the build constraint `e2e && launcherpid1` and run with `make launcher-pid1-smoke`, not with `make e2e` (lead, 2026-12-07).
- The `pid1` steps and the driver (lead, 2026-12-08). Q1: the driver does not run Docker, and `make launcher-pid1-smoke` is not a gate of the driver. The agent checks `go vet -tags 'e2e launcherpid1' ./e2e/` and the unit tests. The lane runs the target by hand after the run and pastes its output in the pull request body. Q2: the jobs API has only the fixed steps `tofu init` and `tofu plan`, so the image puts the step helper on its PATH as `tofu` (`/usr/local/bin/tofu`). The helper maps `init` to the test mode and `plan` to exit 0. The mode comes from the read-only mounted file `/step-helper-mode`. This is test only, with no API change. Q3: the helper mode `term-pid1` calls `kill(1, SIGTERM)` and then waits on a timer bound to a context. It drives `TestLauncherPID1StopOnStepSignalIsRecorded`.
- Steps start in their own step session (`Setsid`). This extends ADR 134 decision 5, and ADR 414 records it as "The step session".
- Rev2 of this change (lead: take rev2's fixes): the scan proves that it can see (reason `proc`); the wait for the helper is bounded in a goroutine, and mode `pid1` then exits; the helper skips its own process ID; each helper guard is its own requirement; with a separate step user, the group kill at a timeout and a cancel goes through the helper, with a bounded wait.
- Rev2 non-blocking: in mode `subreaper`, the helper refuses `getppid() == 1` and checks its parent again before each signal. The spec states the zombie limit and names each limit of the sweep.
- B6 (lead, 2026-12-06, option 2: a gate): no step runs as a separate step user on main, because no production code uses `launcher.StepUser` and the step command has no `Credential`. So the change has two parts. Part 1 builds now. Part 2 is decisions 12 and 16, the helper parts of decisions 4, 5 and 14, and their tasks. Task 0.3 stops part 2 until the change `launcher-step-user` is on main.
- Rev2 non-blocking, version 3: the helper never starts from a path that a step can write. `copy` writes mode 0711. The helper reads no environment, socket or secret. The reap reads `comm` of the zombie before it reaps it. The refusal of a failed subreaper call matches decision 1.

Kernel facts that the design uses (man-pages 6.19):

- kill(2): "If pid equals -1, then sig is sent to every process for which the calling process has permission to send signals, except for process 1 (init)". Also: "on Linux the call kill(-1,sig) does not signal the calling process". The call fails with `EPERM` only when the caller "does not have permission to send the signal to any of the target processes".
- pid_namespaces(7): a process "can see (e.g., send signals with kill(2) ...) only processes contained in its own PID namespace and in descendants of that namespace". When the init process of a namespace ends, "the kernel terminates all of the processes in the namespace via a SIGKILL signal".
- pid_namespaces(7): "Only signals for which the "init" process has established a signal handler can be sent to the "init" process by other members of the PID namespace."
- PR_SET_CHILD_SUBREAPER(2const): an orphan is "reparented to the nearest still living ancestor subreaper". The flag is "not inherited by children created by fork(2) and clone(2)". It needs no privilege.
- kill(2) on permission: "the real or effective user ID of the sending process must equal the real or saved set-user-ID of the target process", unless the sender has `CAP_KILL`.
- pidfd_open(2) gives a file descriptor that refers to one process. pidfd_send_signal(2) signals the process of that descriptor, so a reused process ID does not get the signal. Both need no privilege.

## Decisions

1. The launcher selects its cleanup mode one time, at its start, before the first step. The order is: `pid1` when `getpid()` is 1; else `subreaper` on Linux, with the call `prctl(PR_SET_CHILD_SUBREAPER, 1)`. When the call fails, the mode stays `subreaper`, and the launcher refuses the first step. The launcher writes `RecordSweepFailure` with the reason `subreaper`. It records the begin of the first step, does not start its command, and sends its step end with exit code -1, `cleanupMode` `subreaper` and `sweepFailure` `subreaper`. Then it finishes the phase as failed. A build for a system other than Linux has no subreaper and always gets `process-group`.
2. The mode does not change during the run. Each step uses the mode of the start.
3. The process-group kill of the step runs first in every mode, as a layer. Every kill site uses one path. The kill sites are end of step, timeout, cancel, stop signal, grace, end of context, lost claim and `checkStarted`. With no step user, the launcher sends `kill(-pgid)` itself. `ESRCH` is success. Any other error fails the step and the phase with the message `the launcher could not signal the process group of the step`. The error goes to the log of the launcher. No next step starts, and a log line alone is not the result. With a step user, the path is `dustpan-step-child` (decision 16). The launcher never reaps the step process before the group kill. At a site where the step still runs (timeout, cancel, stop signal, grace, end of context, lost claim, `checkStarted`), the unreaped leader keeps the PGID, so the launcher kills the group directly, with no wait first. Only at the end-of-step site does the launcher wait for the end of the step on a pidfd (`pidfd_open` and a blocking `epoll_wait`, which does not reap), kill the group, then reap (lead, 2026-12-06). The zombie keeps its process ID, so the process group ID cannot be used again before the kill. Task 2.18 owns the single reaper that replaces the `cmd.Wait` goroutine (`pkg/launcher/run/step.go:324` on main). No other task adds a second reaper of the step command. The orphan reap of decision 4 (task 2.17) stays. The sweep runs after the group kill and before the wait for the output pipe. So an escapee that holds the pipe cannot delay the end of the step by `pumpWait`.
4. Mode `pid1`: one round is four parts. Parts (b) and the reap of the helper are part 2. (a) The launcher checks that `getpid()` is 1, then calls `kill(-1, SIGKILL)`. (b) With a separate step user, it runs the sweep helper and waits for its end, under the bound (decision 12). (c) It checks the visibility of `/proc` (decision 14), then reaps the helper and each zombie child with its record. (d) It scans `/proc` again. The round ends the sweep when the scan lists no process other than the launcher and its helpers. In part 1, the only exemption is the launcher. Part 2 adds the sweep helper. The return value of `kill(-1)` is not proof.
5. Mode `subreaper`: one round is four parts. Parts (b) and the reap of the helper are part 2. (a) The launcher walks `/proc` for each process whose parent is the launcher, and signals it through a pidfd (decision 11). (b) With a separate step user, it runs the sweep helper, which does the same walk as the step user. (c) It checks the visibility of `/proc` (decision 14), then reaps the helper and each zombie child with its record. (d) It scans `/proc` again. The round ends the sweep when the launcher has no child. Escapees of the step become children of the launcher, so the scan sees them. Mode `subreaper` never calls `kill(-1)`.
6. Mode `process-group`, only on a platform with no subreaper: no sweep beyond the existing group kill. Each step log gets the record that a process that leaves the process group can stay.
7. The bound: at most 64 rounds and at most 5 seconds for one sweep. At the bound, or when a process stays, the sweep fails closed (see Failure modes). The failure record names the bound: `cap-rounds` or `cap-time`. The reason `survivor` and the reason `cap-rounds` follow two rules. A sweep fails with `survivor` when the scan lists the same processes in 3 rounds in a row, or when a kill fails and the next scan lists the same processes as the scan before it. More rounds cannot end such a process. A sweep fails with `cap-rounds` when the set of processes changes in each round, for example because a step forks without a stop, and round 64 still leaves a process.
8. The record of a killed process holds its process ID and its `comm` name only. The launcher reads `comm` from `/proc/<pid>/comm` of the zombie, before the reap. It never reads `environ` or `cmdline`. The reap runs only when no step command, no `dustpan-step-child` process and no helper (part 2) runs, so it never takes the status that an `exec.Cmd` waits for. `dustpan-step-child` is the short-lived step-user child of `launcher-step-user` (its decision 6) that does each action as the step user. With no step user, no `dustpan-step-child` starts. `wait4(-1, WNOHANG)` does not give the process ID before the reap, and the reap removes `/proc/<pid>`. So the launcher first finds each zombie child in the scan of `/proc` (state `Z`, parent the launcher), which gives the process ID and leaves the zombie. It reads `comm`, then reaps that process ID with `wait4(pid, WNOHANG)`. A reaped process is gone from `/proc`, so the scan does not count it. The zombie limit: while a step command, a `dustpan-step-child` process or a helper (part 2) runs, no orphan is reaped. Each zombie keeps its process ID until the next reap and counts against the process limit of the pod or the host.
9. A failed sweep finishes the phase as failed, with the message `step <name>: the process sweep left <n> processes`, `step <name>: the process sweep stopped at its cap of 64 rounds` or `step <name>: the process sweep stopped at its cap of 5 seconds after <n> rounds`. The launcher starts no next step and ends with exit code 0, because the server has the outcome (ADR 134 decision 10). The runner then deletes the Job or the sandbox. In mode `pid1`, the end of the launcher also ends every process of the namespace.
10. The step end carries the mode (`protocol.StepEnd.CleanupMode`). The server checks it on an allowlist, stores it in `job.StepRecord.CleanupMode`, and the jobs API shows it as `cleanupMode`.
11. The walk of `/proc`, in the launcher and in the helper (part 2): for each target, read `/proc/<pid>/stat` (the parent and the start time), open the target with `pidfd_open`, and read the stat file again. When the start time is not the same, or the entry is gone, send no signal; the next round scans again. Else send `SIGKILL` with `pidfd_send_signal`, and close the descriptor.
12. Part 2 (gated by task 0.3). The sweep helper. It is the launcher binary, selected by the base name `dustpan-sweep-helper` in `launcher.Parse`. Its argument lists are `pid1` and `subreaper`. It has no `group` list: the group kill of a separate step user goes through the step-user child (decision 16). The launcher starts it only when the step runs as a separate step user, with `exec.Cmd`, `Path` `/proc/self/exe` (never a path that a step can write, such as the `emptyDir` of `copy --dest` with mode 0777), `Args[0]` `dustpan-sweep-helper`, `SysProcAttr.Credential` of the step user, an empty environment, no extra file, `Setsid` and `Pdeathsig` `SIGKILL`. Each of these is a guard with its own requirement and test. The helper checks its argument list again, sets `PR_SET_NO_NEW_PRIVS` and `PR_SET_DUMPABLE` 0, and refuses a non-empty environment and a session ID other than its process ID, all before any signal. In mode `pid1`, it checks that `getppid()` is 1, then calls `kill(-1, SIGKILL)`. In mode `subreaper`, it refuses `getppid() == 1`, does the walk of decision 11 for the children of `getppid()`, skips its own process ID, and checks `getppid()` again before each signal. It reads only `/proc`: no environment variable, no socket, no secret and no token file. A step that starts the binary as `dustpan-sweep-helper` gets no privilege, because the helper has the user ID of the step. It exits with 0, or with 1 and one line on its standard error. The launcher reads the start time of the helper after the start. It waits for the helper in a goroutine with a pidfd wait that does not reap, so the helper stays a zombie child for the visibility check. The wait stops at the rest of the bound. The launcher cannot signal the helper, so it does not kill it. A start failure, a nonzero exit, an end by a signal or the bound fails the sweep with the reason `helper`, and no next round runs. In mode `pid1`, the launcher then sends the step end, finishes the phase as failed and exits, so the kernel ends the helper and the namespace. The goroutine of the wait can stay after the bound, because the launcher cannot signal the helper. It ends when the helper ends. In mode `pid1`, the launcher exits, so it ends then. In mode `subreaper`, it ends at the latest when the launcher ends and `Pdeathsig` ends the helper. The tests end each helper that they start, fake or real, before they return, so `goleak.VerifyTestMain` passes. The guide says why the goroutine can stay.
13. The step end carries the reason of a failed sweep or a refused start (`protocol.StepEnd.SweepFailure`, JSON `sweepFailure`). The values are `subreaper`, `survivor`, `cap-rounds`, `cap-time`, `proc` and `helper` (reserved for part 2), or empty when the sweep succeeded. The server checks it with `job.ParseSweepFailure`. For a value that is not empty, the server writes the audit entry `runner.step.sweep-failed` with outcome failure. Its `Reason` holds the reason, the claim, the job and the step. The handler writes the entry before it answers 204. When the write fails, it answers 503, and the existing retry of the step end sends the end again. So the server has at least one entry for each failed sweep.
14. The visibility of `/proc`, before each scan, in every mode: `/proc/self` resolves to the decimal `getpid()`; `/proc/self/mountinfo` shows a `proc` mount at `/proc` with no `hidepid` other than `0` or `off` and no `subset=pid`; in part 2, with a step user, the scan lists the helper with the start time of decision 12. A read that fails with `EACCES` or `EPERM` means the scan cannot see. Only `ENOENT` and `ESRCH` mean gone. Each failure gives the reason `proc`.
15. The step session. The launcher starts each step command with `Setsid` in place of `Setpgid`. The kernel refuses both together with `EPERM`. The step command is the leader of its step session and of its process group, so the group kill reaches the same set as before. The session ID of the step changes: before, it was the session of the launcher; now it is the process ID of the step. `StepState.Sid` of `130-138-launcher-steps-execution` stores it at the start. `validateProcess` gets the invariant: when `Pid` and `Sid` are both above 0, `Sid` is `Pid`. A state file with another session fails closed with `ErrStepState`. The same task updates the comments of `StepState.Sid` and of the known limit of `endOrphan`, which describe the session of the launcher.
16. Part 2 (gated by task 0.3). With a separate step user, every kill site goes only through `dustpan-step-child` of `launcher-step-user` (its decision 14 and task 3.8). The kill sites are end of step, timeout, cancel, stop signal, grace, end of context, lost claim and `checkStarted`. The launcher sends no group signal itself. The group kill does not go through the sweep helper, and the helper has no group path (lead, 2026-12-06). With no step user, no child starts, and the launcher kills its own group (decision 3). The child gets `group <pgid> INT` or `group <pgid> KILL`, with the times of ADR 134 decision 9. The child path keeps the rule of decision 3: at a running site, the child kills the group with no wait first; at the end-of-step site, the pidfd wait, the group kill, then the reap after the child ends. The reaper is the single reaper of task 2.18. `launcher-step-user` defines the child, its argument list and its guards. A failed signal fails the step closed, as that change says. This change adds only the bounds below. Each wait for `dustpan-step-child`, and the wait for the step command after the `KILL`, stops at 5 seconds. At that bound the step fails with the reason `helper`, and mode `pid1` exits as in decision 12. The reason stays `helper`: the step-user child is also a helper process of the launcher.
17. The named limits. A crash of the launcher in mode `subreaper` can leave processes. Mode `subreaper` reaches only processes below the launcher in the process tree. A process that `docker exec` or `kubectl exec` starts in the container of the launcher is not below the launcher. Mode `subreaper` does not reach it. In mode `pid1`, the sweep ends it like a process of the step, or fails with `survivor` when it cannot. A helper that passes its bound in mode `subreaper` can stay until the launcher ends and `Pdeathsig` ends it (part 2). The zombie limit of decision 8. The guide names each one.
18. The capability rule. The sweep adds no capability, and the launcher gets no `CAP_KILL`. The capability rule is in launcher-step-user: run mode only; with a step user, permitted and effective are exactly CAP_SETUID and CAP_SETGID, ambient is empty and NoNewPrivs is 1; with no step user, all three sets are empty after capset and NoNewPrivs is 1; the bounding set is not checked. If this text and launcher-step-user differ, launcher-step-user is correct.

## Structure

The structure that makes the bug class "the launcher sends `kill(-1)` outside its own namespace" impossible:

- The unexported interface `sweeper` in the NEW file `pkg/launcher/run/sweep.go` has one method, `sweep(ctx) (sweepResult, error)`, and one method `mode() protocol.CleanupMode`.
- In `pkg/launcher/run`, the unexported type `pid1Sweeper` is the only code that calls `kill(-1, ...)`. Only its constructor `newPID1Sweeper(sys procSys)` can make it. The constructor returns `errNotPID1` when `sys.getpid()` is not 1. In the helper (part 2), the only call of `kill(-1, ...)` is behind the `getppid() == 1` check.
- The unexported function `selectSweeper(sys procSys) sweeper` is the only caller of the three constructors. `run.Run` calls it one time, before the first step, and keeps the result in the unexported field `phaseRun.sweeper`.
- The unexported interface `procSys` holds the system calls of the sweep: `getpid`, `kill`, `waitEnd`, `wait4`, `setChildSubreaper`, `pidfdOpen`, `pidfdSendSignal`, and the read of `/proc` through an `*os.Root`. `pidfd_open` is the local constant 434 and `pidfd_send_signal` the local constant 424, the same on `amd64` and `arm64`. The Linux implementation is in the NEW file `pkg/launcher/run/sweep_linux.go`. The other implementation is in the NEW file `pkg/launcher/run/sweep_other.go` (`//go:build !linux`), and its `setChildSubreaper` returns `errNoSubreaper`. Only `errNoSubreaper` selects mode `process-group`. Any other error of `setChildSubreaper` gives `errSubreaperRefused`, and `run.Run` refuses the first step. Tests give a fake `procSys`, so each layer gets a hostile test without a real namespace.
- The type `procwalk.Walker` in the NEW package `pkg/launcher/procwalk` is the only code that calls `pidfd_send_signal`. Its one method signals a target only after the identity check of decision 11. The sweep of the launcher and the helper (part 2) both use it. It takes the system calls as an interface, so tests give a fake.
- Part 2. The unexported interface `helperRunner` starts the sweep helper and waits for it. Its implementation is in the NEW file `pkg/launcher/run/sweephelper.go`, the only new file with `exec.Cmd` in this change. The file `pkg/launcher/run/identity.go` of `launcher-step-user` also has `exec.Cmd`, for the step-user child. This change calls that child for the group kill and adds no second start path for it. The code of the helper mode is in the NEW package `pkg/launcher/sweephelper`, with its own fake system for tests.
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

// SweepFailure is the reason of a failed sweep or a refused start.
type SweepFailure string

const (
	SweepFailureNone      SweepFailure = ""
	SweepFailureSubreaper SweepFailure = "subreaper"
	SweepFailureSurvivor  SweepFailure = "survivor"
	SweepFailureCapRounds SweepFailure = "cap-rounds"
	SweepFailureCapTime   SweepFailure = "cap-time"
	SweepFailureProc      SweepFailure = "proc"
	SweepFailureHelper    SweepFailure = "helper" // reserved for part 2
)

type StepEnd struct {
	// ... existing fields ...
	CleanupMode  CleanupMode  `json:"cleanupMode"`
	SweepFailure SweepFailure `json:"sweepFailure,omitempty"`
}
```

Job domain (`pkg/job/step.go`):

```go
type CleanupMode string // values as in the protocol

// ParseCleanupMode returns ErrInvalid for a value that is not
// "pid1", "subreaper" or "process-group", also for "".
func ParseCleanupMode(s string) (CleanupMode, error)

// ParseSweepFailure returns ErrInvalid for a value that is not
// "", "subreaper", "survivor", "cap-rounds", "cap-time", "proc" or "helper".
func ParseSweepFailure(s string) (SweepFailure, error)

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

Runner API, `POST /runner/v1/...` step end (`internal/api/runnerapi/session.go`): the request JSON gets `"cleanupMode": "pid1" | "subreaper" | "process-group"` and `"sweepFailure"` with a value of decision 13. An empty or unknown `cleanupMode`, or an unknown `sweepFailure`, gives status 400, error code `invalid`, and the audit entry `runner.step.end-refused` with outcome denied. The authorization is the handoff token of the claim, as today.

Audit (NEW action `runner.step.sweep-failed`, `internal/api/runnerapi/session.go`): outcome failure, in the namespace of the pool, with `JobID` of the job. `Reason` is `sweep failed: reason <reason>; claim <operation> token <n>; job <job>; step <step>`. The audit API shows it: `curl -H "Authorization: token $DUSTPAN_ADMIN_TOKEN" "$SERVER/api/audit/entries?organization=acme&pageSize=50"`.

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
- Part 2, at a failed helper: `the sweep helper did not end the processes of the step user: <error>.`
- Part 2, from the helper, on its standard error: `the sweep helper refused kill(-1): its parent is process <n>, not process 1.`
- Part 2, from the helper, on its standard error: `the sweep helper refused the walk: its parent is process 1.`
- Part 2, from the helper, on its standard error: `the sweep helper stopped: its parent changed from process <n> to process <m>.`
- At a failed visibility check: `the process sweep cannot see every process of the step: <check>.`

## Risks

- A tool that starts a daemon on purpose loses it at the end of the step. This is the intent of ADR 414.
- A crash of the launcher in mode `subreaper` can leave processes on a host. Mode `process-group` runs no step, because the mode `run` is Linux only. Only mode `pid1` has the kernel kill.
- A future helper process of the launcher of the same user would be killed by `kill(-1)`. Task 1.8 guards this.
- Part 2: the step user must be able to run the launcher binary. If it cannot, each sweep fails with the reason `helper`. The guide gives the file mode.
- `copy` writes the launcher binary with mode 0711, so the step user cannot read it. The kernel makes a process not dumpable when it executes a file that it cannot read (`would_dump` in fs/exec.c, with the default `fs.suid_dumpable` 0). So no process of the step user can `ptrace` the helper (part 2), also before the helper sets `PR_SET_DUMPABLE` 0. If that layer fails, a traced helper can fail or skip a kill, but the scan still finds a survivor, and the sweep fails closed.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| boundary check | Part 2. The helper accepts only the argument lists `pid1` and `subreaper`. It refuses `group` and every other list. It refuses a non-empty environment and a session ID other than its process ID. | `TestSweepHelperRefusesAnUnknownArgumentList`, `TestSweepHelperRefusesAnEnvironment`, `TestSweepHelperRefusesAnotherSession`. |
| limit | Part 2. The helper sets `PR_SET_NO_NEW_PRIVS` and `PR_SET_DUMPABLE` 0 before any signal. The launcher starts it from `/proc/self/exe`, with an empty environment and `Setsid`. | `TestSweepHelperSetsNoNewPrivsFirst`, `TestSweepHelperSetsNotDumpableFirst`, `TestHelperRunnerGivesAnEmptyEnvironment`, `TestHelperRunnerStartsANewSession`, `TestHelperRunnerExecsProcSelfExe`, `TestSweepHelperGuardsOnTheRealKernel`. |
| boundary check | Accept a `/proc` entry only when its name is a decimal number above 0 that fits an `int`. Cut `comm` to 15 bytes and escape control characters before it goes to a record. | A fake `/proc` with entries `self`, `0`, `-1`, `99999999999999999999` and a `comm` with a newline and an escape sequence: none is a target, and the record holds the escaped text. |
| encode or contain | Only `pid1Sweeper` calls `kill(-1)`. Its constructor needs `getpid() == 1`, and its sweep checks `getpid() == 1` again at the call. In part 2, the helper calls `kill(-1)` only after `getppid() == 1`. `/proc` is read through `os.Root`. | A fake `procSys` with `getpid() == 4242` given straight to `pid1Sweeper.sweep`: no `kill(-1)` call, and the error `errNotPID1`. Part 2: a fake helper system with `getppid() == 4242`: no `kill(-1)` call, and exit code 1. |
| limit | At most 64 rounds and 5 seconds for one sweep. The failure record names the bound. | A fake `procSys` that adds a new child after each round: the sweep stops at round 64 with `errSweepCap` and the reason `cap-rounds`. A fake clock that passes 5 seconds in round 3: the reason is `cap-time`. |
| authorize at point of use | The walk signals a target only through a pidfd, after the start time of `/proc/<pid>/stat` is the same before and after `pidfd_open`. Mode `subreaper` signals a target only when its stat file names the launcher as its parent. Every mode checks that `/proc/self` resolves to `getpid()`, that the mount has no `hidepid` and no `subset=pid`, and, in part 2, that the scan lists the running helper. `EACCES` means the scan cannot see. | A fake `/proc` where process 77 has another parent: no kill of 77. A fake where process 77 gets a new start time after `pidfd_open`: no `pidfd_send_signal`. A fake `/proc` where `self` is `4242`, in each mode: the reason is `proc`. A mountinfo with `hidepid=2` or `subset=pid`, a scan without the helper (part 2), and a stat read with `EACCES`: the reason is `proc`. |
| fail closed | The proof is the new scan of `/proc`, never the return value of a kill. A survivor in the scan, a failed helper (part 2), an error other than `ESRCH`, or the cap: write `RecordSweepFailure`, send the step end with `sweepFailure`, finish the phase as failed, start no next step. On Linux, a failed subreaper call refuses the first step. The server stores the reason in the audit entry `runner.step.sweep-failed`. | A fake `procSys` whose `kill` gives `EPERM` and whose `/proc` keeps process 77: the phase fails, the next step does not start, and the audit has one failure record. A fake whose `kill(-1)` returns 0 but whose `/proc` keeps process 77: the sweep fails with `survivor`. A fake `procSys` with `getpid() == 4242` whose `setChildSubreaper` gives `EINVAL`: no step starts, and the step end has `sweepFailure` `subreaper`. A step end with `sweepFailure` `survivor`: the stored audit entry holds the reason. |

Each guard has a comment when it repeats another layer, for example: "Defense in depth: the constructor checks the process ID too; this check stays so that a new caller cannot skip it."

## Diagrams

```text
while the step runs, each kill site uses the group kill path:
  timeout, cancel, stop signal       -> group INT, then group KILL after the grace period
  end of the context, lost claim     -> group KILL
  [part 2] checkStarted refusal      -> group KILL
group kill path (decision 3, decision 16):
  no step user:      kill(-pgid) by the launcher; ESRCH ok; other error -> step and phase fail
  [part 2] step user: dustpan-step-child group <pgid> INT|KILL, wait <= 5 s; the launcher sends no group signal

running site (timeout, cancel, stop signal, grace, end of the context, claim lost, checkStarted)
  -> group kill(pgid, INT|KILL)           directly, no pidfd wait and no reap first

step command ends (end-of-step site)
  -> pidfd wait (epoll_wait on pidfd_open) NEW: the step command stays a zombie
  -> group kill(pgid, KILL)               through the group kill path (step session, Setsid)
  -> reap the step command                NEW: only after the group kill
  -> sweeper.sweep()                      NEW
       pid1:       getpid()==1 -> kill(-1) -> [part 2 helper: getppid()==1 -> kill(-1); wait in goroutine, bound]
                   -> visibility check -> reap+record -> scan /proc -> repeat (cap)
       subreaper:  walk /proc (pidfd, start time) -> [part 2 helper: same walk, skips itself; wait, bound]
                   -> visibility check -> reap+record -> scan /proc -> repeat (cap)
       group:      record "can stay"
  -> wait for the output pipe (pumpWait)  existing
  -> step end with cleanupMode and sweepFailure   NEW fields
  -> server: audit runner.step.sweep-failed when sweepFailure is set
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
| Step to launcher | D | A step kills or signals the helpers of the launcher. The credential helper and the job proxy are goroutines of the launcher process. As PID 1, the launcher gets only the signals that it handles; `SIGKILL` and `SIGSTOP` from a step do not arrive. | encode or contain | The launcher starts no process of its own other than the command of a step and the sweep helper (part 2). The helper starts after the `kill(-1)` of the launcher. `SIGTERM` or `SIGINT` from a step only stops the phase, with a record. | `TestLauncherStartsOnlyTheStepAndTheSweepHelper`: an `ast` scan of `pkg/launcher` and `cmd/dustpan-launcher` finds `exec.Cmd` only in `command.go`, `step.go` and, in part 2, `sweephelper.go`. The e2e step `TestLauncherPID1StopOnStepSignalIsRecorded`: a step in helper mode `term-pid1` sends `SIGTERM` to process 1, and the phase ends with a record. |
| Step to launcher | T | PID reuse during the walk of `/proc`: the launcher or the helper (part 2) signals a process that is not the one it read. | authorize at point of use | The walk signals only through a pidfd. After `pidfd_open`, it reads the start time again. When the start time is not the one of the scan, it sends no signal. Records come from zombie children before the reap; only the launcher can reap them, so their process ID cannot be reused. | `TestSweepWalkRefusesAReusedPID`: a fake where process 77 has start time 1000 in the scan and 2000 after `pidfd_open`; no `pidfd_send_signal`, and the next round scans again. Removal test: without the identity check, the fake records a signal to the new process 77. `TestSweepRecordsTheZombieBeforeTheReap`. `TestSubreaperSkipsAProcessOfAnotherParent`. |
| Step to launcher | E | Part 2. A process of a separate step user survives the `kill(-1)` of the launcher, because the launcher has no `CAP_KILL`. | fail closed | The sweep helper runs as the step user and ends the process. The new scan of `/proc` proves it. Without the helper, the scan finds the survivor and the sweep fails. | `TestSweepHelperEndsAStepUserSurvivor`: a fake whose `kill(-1)` spares process 77 of the step user, and a fake helper that ends it; the scan is empty and the sweep succeeds. Removal test: without the helper, the sweep fails with `survivor`. The e2e step `TestLauncherPID1SweepsAStepUserEscapee`. |
| Step to launcher | T | A zombie that the launcher reaped is counted as a survivor, or a zombie that is not reaped hides a survivor. | fail closed | The launcher reaps each zombie child before the scan. A reaped process is gone from `/proc`. A zombie of another parent still counts. | `TestSweepDoesNotCountAReapedZombie`: a fake zombie child 77; after the reap, the scan is empty and the sweep succeeds. Removal test: without the reap, the sweep fails with `survivor`. `TestSweepCountsAZombieOfAnotherParent`: the sweep fails with `survivor`. |
| Step to helper | T | Part 2. A process of the step user attaches to the helper with `ptrace` or sends it `SIGSTOP`, so the helper skips a kill. | fail closed | The helper has no right beyond the step user. The launcher waits for the helper in a goroutine and stops at the bound. A helper that ends by a signal fails the sweep. Mode `pid1` then exits. | `TestSweepHelperTimeoutFailsClosed`: a fake helper that never ends; the sweep fails with `helper` within the bound. `TestSweepHelperSignalFailsClosed`. `TestPID1SweepExitsAfterAHelperFailure`. The e2e step `TestLauncherPID1StoppedHelperEndsTheNamespace`. `TestSweepHelperSkipFailsClosed`: a fake helper that exits 0 and ends nothing; the scan finds process 77 and the sweep fails. |
| Step to host | E | Part 2. The helper calls `kill(-1)` outside a PID namespace of its own and kills every process of the step user on the host. | encode or contain | The helper calls `kill(-1)` only after `getppid() == 1`. In mode `subreaper`, the helper only walks `/proc`. | `TestSweepHelperRefusesKillAllUnderAnotherParent`: a fake helper system with `getppid() == 4242`; no `kill(-1)` call, and exit code 1. Removal test: without the check, the fake records a `kill(-1)`. |
| Step to launcher | I | The scan cannot see the processes of the step user, for example under `hidepid`, a foreign `/proc` or `EACCES`, so an empty scan looks like proof. | fail closed | The visibility check of decision 14 before each scan; the reason is `proc`. | The tests of task 1.4. |
| Step to helper | E | Part 2. The walk of the helper in mode `subreaper` signals the helper itself, or the children of process 1 after the launcher ends. | encode or contain | The helper skips `getpid()`, refuses `getppid() == 1`, and checks `getppid()` again before each signal. | `TestSweepHelperSkipsItself`, `TestSweepHelperRefusesTheWalkUnderProcessOne`, `TestSweepHelperStopsWhenItsParentChanges`. |
| Step to launcher | D | Part 2. A step of a separate step user ignores or outlives the group kill at a kill site, so the launcher hangs. | limit | Every kill site goes only through `dustpan-step-child` of `launcher-step-user`. The launcher sends no group signal itself. Each wait stops at 5 seconds with the reason `helper`. | `TestGroupKillOfAStepUserGoesThroughTheStepChild` (one row for each kill site; removal test: a launcher `kill(-pgid)` fails the row), `TestGroupKillHelperBoundFailsTheStep`, `TestGroupKillWaitForTheCommandIsBounded`. |
| Step to launcher | T | The step command is reaped before the group kill. Then its process group ID can be used again, and the kill reaches another group. | authorize at point of use | The launcher never reaps the step process before the group kill. At a site where the step still runs (timeout, cancel, stop signal, grace, end of context, lost claim, `checkStarted`), the unreaped leader keeps the PGID, so the launcher kills the group directly, with no wait first. Only at the end-of-step site does the launcher wait for the end of the step on a pidfd (`pidfd_open` and a blocking `epoll_wait`, which does not reap), kill the group, then reap. This applies with and without a step user. Task 2.18 owns the single reaper. | `TestGroupKillRunsBeforeTheReap`, `TestGroupKillOfAStepUserRunsBeforeTheReap`. Removal test: with the reap first, the test fails. |
| Step to launcher | E | The group kill with no step user fails, and the step continues with only a log line. | fail closed | An error other than `ESRCH` fails the step and the phase. No next step starts. | `TestGroupKillFailureFailsTheStep`. Removal test: when the error only goes to the log, the rows fail. |
| Step to launcher | D | A step floods forks during the sweep, so the namespace is never empty. | limit | Repeat until the namespace or the child set is empty, at most 64 rounds and 5 seconds. At the cap, `RecordSweepFailure` and a failed phase. | `TestSweepStopsAtItsCap`: a fake that adds a child after each round; the sweep stops at round 64, records `cap-rounds` and fails the phase. `TestSweepStopsAtItsTimeCap`: a fake clock; the record is `cap-time`. `TestSweepFailureStartsNoNextStep`: a phase of two steps; after the failed sweep of step 1, the command of step 2 never starts. Removal test: without the cap, the test times out. |
| Step to host | E | A launcher that is not PID 1 sends `kill(-1)` and kills every process of its user on the host. | encode or contain | `kill(-1)` only in `pid1Sweeper`; the constructor and the call check `getpid() == 1`. Mode `subreaper` has no `kill(-1)`. | `TestPID1SweeperRefusesAnotherPID` (fake `getpid() == 4242`, no `kill(-1)` call). Removal test: without the check at the call, the fake records a `kill(-1)`. `TestSubreaperSweepNeverCallsKillAll`. |
| Step to launcher | T | A step writes control characters into its `comm` name to forge lines in the log. | boundary check | Cut `comm` to 15 bytes and escape control characters. The log handler escapes hidden runes too. | `TestSweepRecordEscapesComm`: `comm` `x\ndustpan-launcher: ok` gives one escaped record line. |
| Step to launcher | E | A process of a user that is not the step user survives `kill(-1)` with `EPERM`. | fail closed | The new scan of `/proc` finds it. The phase fails, no next step runs, and mode `pid1` ends the namespace. | `TestSweepFailsClosedOnASurvivor`. `TestSweepDoesNotTrustTheReturnOfKillAll`. |
| Host to launcher | T | The subreaper call fails on Linux, for example under a seccomp profile, so escapees of a step go past the launcher. | fail closed | No fallback on Linux: the launcher refuses the first step and fails the phase. | `TestSelectSweeperRefusesAFailedSubreaperCall`: a fake `setChildSubreaper` that gives `EINVAL`; no step starts and the audit has one failure record. Removal test: without the refusal, the row gets mode `process-group`. |
| Step to launcher | T | A step sets its own subreaper flag, so its orphans do not reach the launcher. | encode or contain | When the step's subreaper dies in the next round, its children move up to the launcher. Mode `pid1` uses `kill(-1)`, which does not depend on the parent. | `TestSubreaperSweepsANestedSubreaper` with the real kernel on Linux. |
| Launcher to server | T | A launcher sends a false or empty cleanup mode, or an unknown sweep failure. | boundary check | The server accepts only `pid1`, `subreaper` and `process-group` (`job.ParseCleanupMode`), and the values of `job.ParseSweepFailure`. | `TestStepEndRefusesAnUnknownCleanupMode` and `TestStepEndRefusesAnUnknownSweepFailure` in `internal/api/runnerapi/session_hostile_test.go`, with the audit entry `runner.step.end-refused`. |
| Launcher to server | R | A failed sweep or a refused start leaves no trace on the server. | fail closed | The step end carries `sweepFailure`. The server writes the audit entry `runner.step.sweep-failed` before it answers 204, and answers 503 when the write fails. | `TestStepEndAuditsTheSweepFailure`: a step end with each reason; the test reads the stored entry from the audit store and checks the action, the outcome failure, the job and the reason. Removal test: without the write, no entry is stored. `TestStepEndAuditWriteFailureAnswers503`. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| Select mode | `prctl(PR_SET_CHILD_SUBREAPER)` fails on Linux. | None. | The first step is refused. Phase failed, failure record with the reason `subreaper`, no step runs. |
| Sweep | A process stays after `kill(-1)` (`EPERM`). | Rounds up to the cap. | Phase failed, no next step. Mode `pid1`: the launcher ends, and the kernel ends the namespace. |
| Sweep | The cap of 64 rounds or 5 seconds. | None. | Phase failed, no next step, record of the bound that stopped the sweep (`cap-rounds` or `cap-time`). |
| Sweep | `/proc` cannot be read, `/proc/self` is not `getpid()`, the mount has `hidepid` or `subset=pid`, the scan does not list the helper (part 2), or a read gives `EACCES`. | None. | Phase failed, no next step, record of the failure with the reason `proc`. |
| Sweep | Part 2. The helper cannot start, exits with a code other than 0, ends by a signal, or passes the bound. | None. | Phase failed, no next step, record with the reason `helper`. Mode `pid1`: the launcher exits, and the kernel ends the namespace. Mode `subreaper`: a stopped helper can stay until the launcher ends. |
| Step | The group kill with no step user gives an error other than `ESRCH`. | None. | Step and phase failed with the message `the launcher could not signal the process group of the step`. The error goes to the log of the launcher. No next step. |
| Step | Part 2. With a separate step user, the step-user child of a group kill or the step command passes 5 seconds after the `KILL`. | None. | Step and phase failed with the reason `helper`, no next step. Mode `pid1`: the launcher exits. |
| Sweep | A target has a new start time after `pidfd_open`. | The next round scans again. | No signal to the new process. The bound applies. |
| Launcher | The launcher crashes in mode `pid1`. | None. | The kernel ends every process of the namespace. The claim follows the rule of a lost claim. |
| Launcher | The launcher crashes in mode `subreaper`. | The restart cleanup of the step state ends the process group of the step. | An escapee can stay. The guide says so. |
| Report | The step end with `cleanupMode` fails. | The existing retry of the step end. | As today. |
| Report | The server cannot write the audit entry `runner.step.sweep-failed`. | The server answers 503; the existing retry of the step end. | The step record is stored. The entry is written on a retry, so the server has at least one entry. |

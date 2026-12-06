## Context

ADR 134 decision 11 says that a step runs as a separate step user where the place allows it. On main, `launcher.StepUser` exists but no production code uses it. The step command has no `Credential`. This change applies the rule to the start of each step, to the directories of the step user and to the signals of a step. The lead answered the open questions and the review items on 2026-12-06. Each decision below names its answer.

## Decisions

1. **One checked value.** The launcher checks the step user once, at its start, before the session exchange. `main.go` reads the flags before `readHandoff`, and `run.Run` checks the step user before `prepareDirs` and the session exchange (note 1). The result is an unexported `stepIdentity`. Only `newStepIdentity` makes one. The phase run holds a `stepIdentity`, not a `launcher.StepUser`.
2. **The source (Q1).** The flags `--step-uid <n>` and `--step-gid <n>` of `run` give the step user (lead, 2026-12-06). The coordinator sets them. `launcher.Parse` puts them in `Args.StepUser`, of type `*launcher.StepUser`, nil with no flags. The grammar is decimal digits with no leading zero, at most 4294967294 (notes 9, B7, lead, 2026-12-06). This extends ADR 134 decision 3. Only the Firecracker and gVisor coordinators set them (Q2). The Kubernetes coordinator and the `process` sandbox set no step user (Q2, Q6). The NEW follow-up change `launcher-coordinator-step-user` adds the coordinator code (lead, 2026-12-06).
3. **Refusals at the start (Q8).** UID 0, GID 0, the UID of the launcher or the GID of the launcher: `ExitUsage` (lead, 2026-12-06). A step user whose capability sets fail `runner.CheckLauncherCapabilities` (`launcher-coordinator-step-user`): `ExitSandbox`. A work directory that the step user cannot search and write: `ExitSandbox`. No new exit code. The log line for the group is `the step group must not be the group of the launcher (<gid>).`
4. **No step user.** A nil `StepUser` gives a `stepIdentity` of the launcher user. The launcher logs `steps run as the launcher user <uid>:<gid>.` It sets no `Credential` and starts no child.
5. **`launcher.StepUser` (note 2, lead, 2026-12-06).** `Isolated()` is removed, because `newStepIdentity` refuses the launcher UID and GID. `Owner()` takes no argument and returns the step user and its group. It has no fallback to the launcher user. A step user equal to the launcher user is refused, not mapped. The words of ADR 134 decision 11 about `launcher.StepUser.Owner` stay true.
6. **The child of the step user (B1, lead, 2026-12-06).** The launcher keeps only `CAP_SETUID` and `CAP_SETGID`. It has no `CAP_CHOWN`, `CAP_FOWNER`, `CAP_KILL` or DAC capability. Each action as the step user runs in a short-lived child, in a NEW mode `dustpan-step-child` of the launcher binary. `launcher.Parse` selects the mode by the base name of `argv[0]`, as for the sweep helper.
   - Start: `Path` `/proc/self/exe`, `argv[0]` `dustpan-step-child`, an empty `Env`, the `Credential` of `stepIdentity` with empty `Groups`, `Setsid`, `Pdeathsig` `SIGKILL`, and no `ExtraFiles`.
   - The child sets `PR_SET_NO_NEW_PRIVS` and `PR_SET_DUMPABLE` 0 first. It refuses a non-empty environment. It checks its argument list against the allowlist below.
   - Operations: `mkdir <parent> <name>`; `remove <parent> <name>`; `write <parent> <name> <path>` (data from standard input); `read <parent> checkout <path>` (data to standard output); `group <pgid> INT|KILL`.
   - `<parent>` is an absolute, clean path. `<name>` is `checkout`, `home`, `tmp` or `s-<index>` with an index from 0 to 9999.
   - Each path goes through `os.Root` of its directory. The `<pgid>` is a decimal integer above 1.
   - The child ends with exit code 0, or 1 with one line on standard error. It ends itself after 5 seconds. The launcher stops its wait at 6 seconds and fails the operation closed.
   - Files that the child creates get the step user as owner from the credential. No code calls `fchown`.
7. **This change has its own child mode (B1).** It does not reuse the sweep helper of `launcher-namespace-sweep` part 2. That part waits for this change (its task 0.3), and its helper reads only `/proc`. The two modes share the start rules above. A later change may merge them.
8. **The directories (Q4, B3, B8, lead, 2026-12-06).** The child creates the checkout, the home and the temporary directory with `mkdirat`, umask 0077 and mode 0700. It refuses `EEXIST`, also for a link, so no existing directory gets a mode change. It checks owner and mode with `fstat` on the new descriptor. The launcher checks owner, mode and type again with `Lstat` (defense in depth). Each refusal is before the session exchange. The launcher ends with `ExitSandbox` and sends no step end. The directory of each step is in decision 9.
9. **The step root and the directory of each step (lead, 2026-12-06).** The helper socket and the profile files of `launcher-helper-socket` go in the directory of each step, on tmpfs, never in the work directory.
   - The step root: the launcher creates it in the memory volume directory, next to its secrets directory `launcher-<digits>` and not inside it. Its name is `steps-` and the decimal digits of a random `uint32`, as `os.MkdirTemp` gives. The launcher user owns it. The launcher sets mode 0711 on its own directory, so the step user can pass through it but cannot list it.
   - `checkStepRoot` is `checkOwnDir` of `pkg/launcher/volume.go` with mode 0711: `Lstat`, a directory, not a link, mode 0711 and the launcher UID. A refusal ends the launcher with `ExitSandbox` before the session exchange.
   - The directory of each step: `s-<index>` in the step root, with the decimal step index and no leading zero, from 0 to 9999. A higher index fails that step before its start. With a step user, the child creates it with `mkdirat` and mode 0700, as in decision 8. With no step user, the launcher creates it with mode 0700.
   - At the end of each step, the child removes the directory with `os.Root.RemoveAll`. A failed removal starts no later step. The step end of the next step gives the reason, and the launcher ends with `ExitSandbox`. At the end of the phase, the launcher removes the empty step root.
   - Fixed lengths, for the longest socket path of `launcher-helper-socket`: `steps-<digits>` has at most 16 bytes and `s-<index>` at most 6 bytes. `helper.sock` has 11 bytes and `profile` has 7 bytes. The socket path is the memory volume directory plus 36 bytes at most.
10. **The work directory.** The step user must search and write the work directory, which the operator owns. `newStepIdentity` checks this from its mode and owner. A child `mkdir` that fails with `EACCES` maps to `ErrStepUserWorkDir` too.
11. **The start of a step.** `command` sets `SysProcAttr.Credential` to the UID and GID of `stepIdentity`, with an empty `Groups` and `NoSetGroups` false (Q3). With the launcher user, `Credential` stays nil.
12. **A second check at the point of use.** Before `cmd.Start`, `execStep` compares `cmd.SysProcAttr.Credential` with `stepIdentity` again. A mismatch refuses the step.
13. **A check after the start (note 3).** After `cmd.Start`, `checkStarted` reads `/proc/<pid>/status`. All four `Uid:` fields and all four `Gid:` fields must equal `stepIdentity`. The `Groups:` line must be empty. A mismatch, a missing line or a failed read fails the step and kills its group. A read that `hidepid` refuses (`EACCES` or `EPERM`) is a failed read.
14. **The kill path (B1, B2, lead, 2026-12-06).** With a step user, the launcher sends no signal to a group itself, because it would get `EPERM`. At a timeout or a cancel, it runs the child operation `group <pgid> INT`, then `group <pgid> KILL`, with the times of ADR 134 decision 9. A failed child or a failed signal fails the step and the phase. The step end reason is `the launcher could not signal the process group of the step: <error>.` At a lost claim, the launcher signals the group the same way, logs the result and ends with `ExitSandbox`.
15. **The order (B2, lead, 2026-12-06).** Until task 3.8 lands, `newStepIdentity` refuses each step user with `ErrStepUserNoKillPath` and `ExitSandbox`. Task 3.8 removes this refusal in the same pull request as the kill path. `launcher-coordinator-step-user` depends on task 3.8 on main.
16. **The record (Q7, note 6).** The step end carries `runAs` with `uid` and `gid`, also for the launcher user. The server checks it and stores it in the step record body. The job API shows it, or `null` when the record has none (note 8). The session request carries `stepUser`, or no value for the launcher user. For a valid `stepUser`, the server writes one audit entry `runner.phase.step-user` for each phase. A refused `stepUser` writes `runner.session.refused` with a fixed reason. The upload check uses this action too. The other refusals of the exchange keep the handoff refusal events (`runner.handoff-refused`).
17. **The proxy exchange (B5, lead, 2026-12-06).** The proxy exchange shares `protocol.SessionRequest` with the launcher exchange. A proxy runs no step, so `openProxySession` refuses each `stepUser` with reason `step-user-proxy`.
18. **Out of scope (Q5, B3).** The profile credential files, the helper socket server and the peer UID check belong to the separate change `launcher-helper-socket` (lead, 2026-12-06). It puts them in the directory of each step of decision 9. The capability set is defined only in `launcher-coordinator-step-user` (#4825).

## Structure

The bug class is "a step runs as the launcher user, or as an unchecked user, when the operator set a step user". The unexported type `stepIdentity` makes it impossible for the launcher code:

- Its fields are unexported. Only `newStepIdentity` makes a value, and it checks the rules of decision 3.
- `phaseRun` has one field of this type and no other field with a user ID.
- `command` and the child start take the `Credential` only from it.

No golangci-lint rule is needed: no other package can make the type. A test of the package lists the struct fields of `phaseRun` and fails when a new `uint32` user or group field appears.

## Contract

`pkg/launcher/run` (NEW file `pkg/launcher/run/identity.go`):

```go
type stepIdentity struct { /* unexported: uid, gid uint32; separate bool */ }

func newStepIdentity(u *launcher.StepUser, self launcher.Owner, caps runner.CapabilitySets, work fs.FileInfo) (stepIdentity, error)
func (s stepIdentity) credential() *syscall.Credential // nil for the launcher user
func (s stepIdentity) mkdir(ctx context.Context, work *os.Root, name string) error
func (s stepIdentity) signalGroup(ctx context.Context, pgid int, sig syscall.Signal) error
func (s stepIdentity) checkStarted(pid int, proc fs.FS) error
```

`runner.CapabilitySets` is the type that `runner.CheckLauncherCapabilities` takes in `launcher-coordinator-step-user`. `mkdir` and `signalGroup` start the child of decision 6 for a separate step user. For the launcher user, they act in the process, as today.

The child mode, NEW file `pkg/launcher/stepchild/stepchild.go`: `func Main(args []string, env []string, stdin io.Reader, stdout, stderr io.Writer) int`. `cmd/dustpan-launcher/main.go` calls it when `launcher.Parse` gives the mode `dustpan-step-child`.

Sentinel errors, in `pkg/launcher/run/identity.go`:

- `ErrStepUserInvalid`: UID 0, GID 0, the launcher UID or the launcher GID. Wraps `launcher.ErrUsage`. Exit code `launcher.ExitUsage`.
- `ErrStepUserCapability`: `runner.CheckLauncherCapabilities` refused the sets. Exit code `launcher.ExitSandbox`.
- `ErrStepUserWorkDir`: the step user cannot search and write the work directory. Exit code `launcher.ExitSandbox`.
- `ErrStepUserNoKillPath`: a step user before task 3.8. Exit code `launcher.ExitSandbox`. Task 3.8 removes it.
- `ErrStepOwner`: a directory exists, or has another owner, mode or type after `mkdir`. Exit code `launcher.ExitSandbox`, before the session exchange.
- `ErrStepCredential`: the started process has another UID, GID or group list, or the read of its status failed. The step fails.
- `ErrStepRoot`: the step root has another owner, mode or type, or is a link. Exit code `launcher.ExitSandbox`, before the session exchange.
- `ErrStepDirRemove`: the child could not remove the directory of a step. No later step starts. Exit code `launcher.ExitSandbox`.
- `ErrStepSignal`: the child could not signal the process group. The step and the phase fail.

`run.Config` gets one field: `StepUser *launcher.StepUser`. Its source is `Args.StepUser` (Q1).

Runner API, step end (`internal/api/runnerapi/session.go`): the request JSON gets `"runAs": {"uid": <n>, "gid": <n>}`. The grammar is the grammar of `stepUser` below, with the range 0 to 4294967294. A missing or bad `runAs` gives 400, error code `invalid`, and `runner.step.end-refused` with outcome denied. When the session has a step user, a `runAs` that differs from it gives the same answer. Authorization: the handoff token of the claim, as today. The job API shows `runAs` on each step, or `null` (`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}`, (read only) `internal/api/jobs/serve.go:184`).

Runner API, session exchange (`internal/api/runnerapi/session.go`): `protocol.SessionRequest` gets `stepUser` as `json.RawMessage`. An absent field means no step user. After the proof and nonce checks, a strict tokenizer checks the raw value (B6, lead, 2026-12-06). Each refusal gives 400, error code `invalid`, and `runner.session.refused` with outcome denied and one fixed reason. The entry holds the reason only, never the raw text.

| Class | Example | Reason |
| --- | --- | --- |
| `null` | `null` | `step-user-null` |
| Empty object | `{}` | `step-user-empty` |
| Not an object | `[3000, 3000]`, `"3000"` | `step-user-type` |
| A key other than `uid` and `gid` | `{"uid": 1, "gid": 1, "groups": [0]}` | `step-user-key-unknown` |
| A key twice | `{"uid": 1, "uid": 2, "gid": 1}` | `step-user-key-duplicate` |
| A key missing | `{"uid": 3000}` | `step-user-key-missing` |
| A nested object or array as a value | `{"uid": {"n": 1}, "gid": 1}` | `step-user-nested` |
| A sign | `-1`, `+1` | `step-user-sign` |
| A fraction | `3000.0` | `step-user-fraction` |
| An exponent | `3e3` | `step-user-exponent` |
| A leading zero | `03000` | `step-user-leading-zero` |
| Not a number | `"3000"`, `true` | `step-user-not-number` |
| Above 4294967294 | `4294967295` | `step-user-range` |
| UID 0 or GID 0 | `{"uid": 0, "gid": 3000}` | `step-user-invalid` |
| Any `stepUser` in the proxy exchange | `{"uid": 3000, "gid": 3000}` | `step-user-proxy` |

The existing reasons of the upload check stay the same. On main, `internal/api/runnerapi/session.go:307-317` gives them: `release`, `body`, `hash-header`, `proof-header`, `proof-key`, `session-unknown`, `session-expired`, `session-retired` and `session-store`. A valid `stepUser` gives one audit entry `runner.phase.step-user` with outcome allowed, the UID and the GID (Q7).

Stored data (B4, lead, 2026-12-06), both values durable:

- `runner.Session` (`pkg/runner/token.go`) gets `StepUser *runner.StepUser`, nil for none. `SessionStore.OpenSession` (`pkg/runner/store.go`) stores it. The conformance suite `pkg/runner/runnertest` tests it first.
- The table `runner_sessions` gets the nullable columns `step_uid` and `step_gid`, with a check that both are null or both are set. The change goes into the one schema file of each dialect: `internal/store/postgres/migrations/0168_baseline.sql` and `internal/store/sqlite/migrations/0168_baseline.sql`. Backup and restore carry both columns. `make generate` regenerates `internal/db`.
- `job.StepRecord` (`pkg/job/step.go`) gets one field `RunAs *job.RunAs`, with `UID` and `GID` of type `uint32`. Nil means no record. It lands through the struct-field preflight.
- The step record is a JSON body, not columns. `stepRecordBody` (`internal/store/jobstore/body.go`) gets `"runAs": {"uid": <n>, "gid": <n>}`, or no key for nil. `job.Recorder.EndStep` (`pkg/job/executor.go`) carries it. The conformance suite `pkg/job/jobtest` tests it first.

The log lines of the launcher, which the e2e step asserts:

- `steps run as the launcher user <uid>:<gid>.`
- `steps run as the step user <uid>:<gid>.`

## Layers (defense in depth)

| Layer | Guard | Hostile case | Removal test |
| --- | --- | --- | --- |
| Boundary: `launcher.Parse` (Q1) | Allowlist: decimal digits, no leading zero, at most 4294967294, both flags or none. | `-1`, `0x10`, `03000`, `4294967295`, `4294967296`, an empty value, one flag alone, a flag twice. | `TestParseRefusesAHostileStepUser` |
| Service: `newStepIdentity` | UID 0, GID 0, launcher UID, launcher GID, 4294967295, capability sets, work directory, no kill path. | Each value given straight to the constructor. | `TestNewStepIdentityRefuses` |
| Child: `stepchild.Main` | Empty environment, operation allowlist, `os.Root` paths, `pgid` above 1. | An unknown operation; `HOME` set; `../x`; `pgid` 0, 1 and -1. | `TestStepChildRefuses` |
| Point of use: `mkdir` | `mkdirat` refuses `EEXIST`; `fstat` in the child; `Lstat` in the launcher. | A directory that exists with mode 0777; a link at the name; a child that made the directory with another owner. | `TestMkdirRefusesAWrongOwner` |
| Point of use: `checkStepRoot` | Type, owner launcher UID, mode 0711, no link. | A step root with another owner; mode 0755; mode 0700; a link at the name. | `TestStepRootRefuses` |
| End of a step: removal | A failed removal starts no later step. | A child that fails `remove` with a separate step user; a child that does not end. | `TestStepDirRemovalFailsClosed` |
| Point of use: `execStep` | `Credential` equal to `stepIdentity`. | A `cmd` whose `Credential` is nil or names UID 0, given straight to the check. | `TestExecStepRefusesAnotherCredential` |
| After the start: `checkStarted` | All four `Uid:` and `Gid:` fields, an empty `Groups:` line. | A saved UID of 0; another `Gid:` field; a `Groups:` line with `0`; no `Uid:` line; `EACCES` from `hidepid`. | `TestCheckStartedRefuses` |
| Kill path: `signalGroup` | A failed signal fails the step and the phase. | A child that returns `EPERM`; a child that does not end. | `TestSignalGroupFailsClosed` |
| Server: step end handler | `runAs` grammar, range 0 to 4294967294, equal to the step user of the session. | No `runAs`; `-1`; `4294967295`; a string; `3001:3000` for a session of `3000:3000`. | `TestStepEndRefusesABadRunAs` |
| Server: session exchange | The `stepUser` grammar of the Contract, after the proof and nonce checks. | One row for each class of the table. | `TestSessionRefusesABadStepUser` |
| Server: proxy exchange | No `stepUser`. | A valid `stepUser` `3000:3000`. | `TestProxySessionRefusesAStepUser` |

Each removal test sends the hostile input straight to its layer, as if every other layer failed. It fails when the guard is removed. Each redundant check gets a comment that names the other layers it does not rely on.

Fail closed: each error above ends the launcher or fails the step. No error falls back to the launcher user. The start refusals and the directory refusals happen before the session exchange, so the coordinator records the exit code with the release of the claim. The step refusals go to the step end, and the server records the step. A refused `stepUser` gets its audit entry.

## Threat model

- A step that tries to read the memory of the launcher: blocked by `PR_SET_DUMPABLE` 0 and by the other UID.
- A step that tries to signal the launcher: blocked by the other UID, because the step has no capability.
- A step that tries to signal the child: the child has the step UID, so a step can kill it. Then the operation fails, and the launcher fails it closed.
- A hostile coordinator or configuration that names UID 0: refused at the boundary and in the constructor.
- A step that tries to read the files of an earlier step: blocked by mode 0700 of each step directory. Also, the child removes the directory at the end of the step.
- A step that tries to list the step root: blocked by mode 0711.
- A link or a directory at the name of a new directory: refused by `mkdirat` with `EEXIST` and by the `Lstat` check.
- A launcher with too many capabilities: refused by `runner.CheckLauncherCapabilities`.

## Risks

- Q2: on Kubernetes, the steps run as the launcher user. The kind spike of task 0.4 may show that a step user there needs a change to ADR 136 decision 2. Then the implementer stops and reports, and the change goes to the owner.
- A child start for each write may be slow for a large checkout. Task 3.9 measures it. A batch of writes in one child is a later change.
- A tool may expect to write outside its home. The guide names the directories the step user owns.

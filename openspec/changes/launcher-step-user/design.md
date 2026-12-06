## Context

ADR 134 decision 11 says that a step runs as a separate step user where the place allows it. On main, `launcher.StepUser` exists but no production code uses it. The step command has no `Credential`. This change applies the rule to the start of each step and to the owner of the directories of a step. The lead answered the open questions on 2026-12-06. Each decision below names its answer.

## Decisions

1. **One checked value.** The launcher checks the step user once, at its start, before the handoff. The result is an unexported `stepIdentity`. Only `newStepIdentity` makes one. The phase run holds a `stepIdentity`, not a `launcher.StepUser`.
2. **The source (Q1).** The flags `--step-uid <n>` and `--step-gid <n>` of `run` give the step user (lead, 2026-12-06). The coordinator sets them. `launcher.Parse` puts them in `Args.StepUser`. This extends ADR 134 decision 3. Only the Firecracker and gVisor coordinators set them (Q2, lead, 2026-12-06). The Kubernetes coordinator and the `process` sandbox set no step user (Q2, Q6, lead, 2026-12-06). No Firecracker or gVisor coordinator code on main sets the flags. The NEW follow-up change `launcher-coordinator-step-user` adds it (lead, 2026-12-06).
3. **Refusals at the start (Q8).** UID 0, GID 0, the UID of the launcher or the GID of the launcher: `ExitUsage` (lead, 2026-12-06). A step user with no `CAP_SETUID` or no `CAP_SETGID` in the effective set of the launcher: `ExitSandbox`. A work directory that the step user cannot search: `ExitSandbox`. No new exit code. A step GID equal to the launcher GID gives `ExitUsage` too (lead, 2026-12-06). The log line is `the step group must not be the group of the launcher (<gid>).`
4. **No step user.** A zero `StepUser` gives a `stepIdentity` of the launcher user. The launcher logs `steps run as the launcher user <uid>:<gid>.` It sets no `Credential`. This is the rule of ADR 134 for the default pod.
5. **The start of a step.** `command` sets `SysProcAttr.Credential` to the UID and GID of `stepIdentity`, with an empty `Groups` and `NoSetGroups` false. So the start clears the supplementary groups (Q3, lead, 2026-12-06). With the launcher user, `Credential` stays nil.
6. **The owner of the directories.** The launcher creates the checkout, the home and the temporary directory, and the directory of each step, through `stepIdentity.mkdir`. The step user and its group own each one, with mode 0700 (Q4, lead, 2026-12-06). It opens the new directory with `O_DIRECTORY|O_NOFOLLOW`, calls `fchown` and `fchmod` on the descriptor, then `fstat`. It refuses a directory whose owner or mode differs. The parent stays with the launcher user.
7. **A second check at the point of use.** Before `cmd.Start`, `execStep` compares `cmd.SysProcAttr.Credential` with `stepIdentity` again. A mismatch refuses the step. This check stays even though only `command` builds the `Credential`.
8. **A check after the start.** After `cmd.Start`, the launcher reads `/proc/<pid>/status` and compares the `Uid:` and `Gid:` lines with `stepIdentity`. A mismatch kills the process group and fails the step. A failed read also fails the step.
9. **The record (Q7).** The step end carries `runAs` with `uid` and `gid`, also for the launcher user (lead, 2026-12-06). The server checks and stores it on the step record. The job API shows it. Also, the session request carries `stepUser`, or no value for the launcher user. For a session request with a `stepUser`, the server writes one audit entry `runner.phase.step-user` with outcome allowed, the UID and the GID. That is one entry for each phase, not for each step. A refused `stepUser` writes the audit entry `runner.session.refused`, with outcome denied and a reason field (lead, 2026-12-06). So one action covers all session refusals. The reasons are `step-user-invalid` and `step-user-range` (Contract).
10. **Out of scope (Q5).** The profile credential files, the helper socket server and the peer UID check belong to the separate change `launcher-helper-socket` (lead, 2026-12-06). It comes after this change and creates them through `stepIdentity`.

## Structure

The bug class is "a step runs as the launcher user, or as an unchecked user, when the operator set a step user". The unexported type `stepIdentity` makes it impossible for the launcher code:

- Its fields are unexported. Only `newStepIdentity` makes a value, and it checks the rules of decision 3.
- `phaseRun` has one field of this type and no other field with a user ID.
- `command` takes the `Credential` only from it. `mkdir` takes the owner only from it.

No golangci-lint rule is needed: no other package can make the type. A test of the package lists the struct fields of `phaseRun` and fails when a new `uint32` user or group field appears.

## Contract

`pkg/launcher/run` (NEW file `pkg/launcher/run/identity.go`):

```go
type stepIdentity struct { /* unexported: uid, gid uint32; separate bool */ }

func newStepIdentity(u launcher.StepUser, self launcher.Owner, caps capSet, work string) (stepIdentity, error)
func (s stepIdentity) credential() *syscall.Credential // nil for the launcher user
func (s stepIdentity) mkdir(parent *os.Root, name string) (string, error)
func (s stepIdentity) checkStarted(pid int, proc fs.FS) error
```

Sentinel errors, in `pkg/launcher/run/identity.go`:

- `ErrStepUserInvalid`: UID 0, GID 0, the launcher UID or the launcher GID. Wraps `launcher.ErrUsage`. Exit code `launcher.ExitUsage`.
- `ErrStepUserCapability`: `CAP_SETUID` or `CAP_SETGID` missing. Exit code `launcher.ExitSandbox`.
- `ErrStepUserWorkDir`: the step user cannot search the work directory. Exit code `launcher.ExitSandbox`.
- `ErrStepOwner`: a directory has another owner or mode after `mkdir`. The step fails with the reason.
- `ErrStepCredential`: the started process has another UID or GID, or the read of its status failed. The step fails.

`run.Config` gets one field: `StepUser launcher.StepUser`. Its source is `Args.StepUser`, from the flags `--step-uid` and `--step-gid` (Q1).

Runner API, step end (`internal/api/runnerapi/session.go`): the request JSON gets `"runAs": {"uid": <uint32>, "gid": <uint32>}`. A missing `runAs` or a value above 2^32-1 gives 400, error code `invalid`, and the audit entry `runner.step.end-refused` with outcome denied. When the session named a `stepUser`, a `runAs` that differs from it gives the same 400 and the same audit entry. Authorization: the handoff token of the claim, as today. The job API shows `runAs` on each step (`GET /api/dustpan/v1/namespaces/{namespace}/jobs/{job_id}`, (read only) `internal/api/jobs/serve.go:184`).

Runner API, session exchange (`internal/api/runnerapi/session.go`): `protocol.SessionRequest` gets `"stepUser": {"uid": <uint32>, "gid": <uint32>}`, or no `stepUser` for the launcher user. A `uid` or `gid` of 0, or a value above 2^32-1, gives 400 and error code `invalid`. Each refusal writes the audit entry `runner.session.refused` with outcome denied and one of these reasons (lead, 2026-12-06):

- `step-user-invalid`: the `uid` or the `gid` is 0.
- `step-user-range`: the `uid` or the `gid` is not a whole number from 0 to 2^32-1, for example -1, 2^32 or a string.

The decode of `stepUser` must not refuse a value before this check, so that each refusal gets its entry. The existing reasons of the upload check stay the same. On main, `internal/api/runnerapi/session.go:307-317` gives them: `release`, `body`, `hash-header`, `proof-header`, `proof-key`, `session-unknown`, `session-expired`, `session-retired` and `session-store`. A valid `stepUser` gives one audit entry `runner.phase.step-user` with outcome allowed, the UID and the GID (Q7). The server keeps the `stepUser` with the job session for the check of `runAs`.

Stored schema: `job.StepRecord` gets `RunAsUID` and `RunAsGID`, after the struct-field preflight. One column each, `INTEGER NOT NULL`, in the SQLite and the PostgreSQL schema files.

The log lines of the launcher, which the e2e step asserts:

- `steps run as the launcher user <uid>:<gid>.`
- `steps run as the step user <uid>:<gid>.`

## Layers (defense in depth)

| Layer | Guard | Hostile case | Removal test |
| --- | --- | --- | --- |
| Boundary: `launcher.Parse` (Q1) | Allowlist: decimal digits, 1 to 10 characters, at most 2^32-1, both flags or none. | `--step-uid -1`, `--step-uid 0x10`, `--step-uid 4294967296`, `--step-uid` without `--step-gid`, a flag twice. | `TestParseRefusesAHostileStepUser` |
| Service: `newStepIdentity` | UID 0, GID 0, launcher UID, launcher GID, missing capability, work directory not searchable. | Each value given straight to the constructor. | `TestNewStepIdentityRefuses` |
| Point of use: `execStep` | `Credential` equal to `stepIdentity`. | A `cmd` whose `Credential` is nil or names UID 0, given straight to the check. | `TestExecStepRefusesAnotherCredential` |
| Point of use: `mkdir` | Owner and mode after `fstat`; no link followed. | A fake `fchown` that does nothing; a link at the name; a directory that exists with mode 0777. | `TestMkdirRefusesAWrongOwner` |
| After the start: `checkStarted` | `/proc/<pid>/status` names the step user. | A fake status with `Uid: 0 0 0 0`; a status that cannot be read; a status with no `Uid:` line. | `TestCheckStartedRefuses` |
| Server: step end handler | `runAs` present, in range, and equal to the `stepUser` of the session when it has one. | No `runAs`; `uid` -1; `uid` 2^32; a string; `3001:3000` for a session of `3000:3000`. | `TestStepEndRefusesABadRunAs` |
| Server: session exchange | `stepUser` absent, or UID and GID from 1 to 2^32-1. Each refusal writes `runner.session.refused` with reason `step-user-invalid` or `step-user-range`. | `stepUser` `0:3000`; `3000:0` (`step-user-invalid`); `uid` -1; `uid` 2^32; a string (`step-user-range`). | `TestSessionRefusesABadStepUser` |

Each removal test sends the hostile input straight to its layer, as if every other layer failed. It fails when the guard is removed. Each redundant check gets a comment that names the other layers it does not rely on.

Fail closed: each error above ends the launcher or fails the step. No error falls back to the launcher user. The start refusals happen before the handoff, so the coordinator records the exit code with the release of the claim. The step refusals go to the step end, and the server records the step.

## Threat model

- A step that tries to read the memory of the launcher: blocked by `PR_SET_DUMPABLE` 0 and by the other UID.
- A step that tries to signal the launcher: blocked by the other UID, because the step has no capability.
- A step that tries to read the files of an earlier step: blocked by mode 0700. Also, the launcher deletes the step directory at its end (ADR 134).
- A hostile coordinator or configuration that names UID 0: refused at the boundary and in the constructor.
- A link that a step leaves at the name of the next directory: refused by `O_NOFOLLOW` and the `fstat` check.

## Risks

- Q2: on Kubernetes, the steps run as the launcher user. The kind spike of task 0.4 may show that a step user there needs a change to ADR 136 decision 2. Then the implementer stops and reports, and the change goes to the owner.
- A tool may expect to write outside its home. The guide names the directories the step user owns.

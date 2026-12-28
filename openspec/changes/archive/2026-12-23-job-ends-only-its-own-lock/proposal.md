---
version: 1
---

Issue: #5941.

## Integration with main

The evidence below describes the original branch. The job token rule now
refuses the forced action in each phase. The service too refuses each
force-unlock of a job with `ErrJobWrite` before it reads the lock
(`job-token-authorization`). Keep that refusal and its audit entry.
An ordinary TFE-compatible unlock compares the job before the service
call. It uses the holder name of `job-token-names-no-person`, never the
name of a person. The HTTP backend treats an unlock of another lock by a
job as a forced action before it compares the lock ID.

## Problem

**Persona: developer.** A developer takes the lock of a workspace, for example to repair a state by hand. A job on the same workspace fails with a lock conflict, which is correct. But a job in its apply phase can also end this lock with a force-unlock. The next write of the developer then fails, and the infrastructure and the state can differ.

The fix of #5941 lets a job end only its own lock in each case but one: the lock names no job, a different person holds it, the grant of the job has `unit:write-forced`, and the job passed `change.apply`. This change removes that case. The rule is then one sentence: a job ends only a lock that names its job.

The user path:

1. **CLI in the job.** `tofu force-unlock` fails.
2. **API.** The answer is 403. It names the holder and says: "A job token ends only a lock that names its job. A person ends this lock with `tofu force-unlock`, outside the job."
3. **API.** The audit log holds one denied entry with the reason "the lock does not name the job of the token".
4. **Docs.** `docs/guides/state-write-gates.md` gives the rule, and the text that OpenTofu shows.

## Evidence

- `Workspace.refuseForcedByOtherJob` in `pkg/workspace/workspace.go`, and `lockTakenByOtherJob` in `internal/api/tfe/state_write.go` and `internal/api/tofuhttp/state_write.go`, let the case pass.
- The rows "opentofu force unlock" and "tfe force unlock" of `TestJobTokenStateGateApplyPhase` expect 200 for it.
- Nothing in the product uses the case. `rg -i 'force-unlock|"UNLOCK"' pkg/launcher pkg/runner cmd internal/cli -g '*.go'` finds no request. No page of `docs/guides` tells a job to run `tofu force-unlock`.
- The answer shows a job no new name. A `LOCK` of the job for the held workspace gets 423 with the holder, and `TestAJobNeverEndsTheLockOfAnotherPerson` compares the two names.

## Fix boundary

- The workspace service refuses each unlock and each force-unlock by a job of a lock that does not name this job, with `workspace.ErrLockTokenMismatch`.
- Each of the two HTTP adapters refuses it from its own read of the workspace, before the gates, with 403 and a denied entry.
- The 403 of the TFE-compatible API has the code `access.denied`. A request to take a held lock keeps 409 or 423, because OpenTofu reads the holder from it.
- A lock that names no job is never the lock of a job, also for a job token that names no job.
- A person keeps each way to end a lock. The lock of a job and the write of state do not change.

Out of scope: the texts of OpenTofu. With the HTTP backend, the CLI shows only the status code of the 403. The guide says so.

## Check

- `TestForceUnlockByAJobKeepsTheLockOfAnotherJob` and `TestUnlockLockByAJobNeedsItsOwnLock` in `pkg/workspace`, for the service alone.
- `TestForceUnlockByAJobKeepsTheLockOfAnotherJob` and `TestUnlockByAJobNeedsItsOwnLock` in `internal/api/tfe`, and `TestUnlockByAJobNeedsItsOwnLock` in `internal/api/tofuhttp`, for each adapter alone.
- `TestAJobNeverEndsTheLockOfAnotherPerson` in `pkg/dustpan`, for the whole server in both phases.
- `TestJobTokenState` in `e2e`, with the OpenTofu CLI on the HTTP backend, and with a direct request to the TFE-compatible API. The CLI cannot initialize a cloud block with a job token, because the token cannot read the organization.

## ADR check

- **ADR 44, a force-unlock fences the old holder.** Not owner-tagged. Current rule: this ADR, with ADR 239, 335. Quote (decision 4): "A forced write is a capability. A state write with `force` set needs the action `unit:write-forced` on the unit." It says what a caller needs, and gives a job no right of its own. No conflict.
- **ADR 49 decision 6 and ADR 239 decision 1.** Not owner-tagged. Current rule: ADR 49 with ADR 239. Quote (ADR 239): "A force-unlock needs `unit:write-forced` on the workspace unit, on the TFE-compatible API and on the http backend." The action stays necessary. For a job it is not sufficient. No conflict.
- **ADR 100 decision 20.** Not owner-tagged. Current rule: this ADR, with the ADRs that change it. Quote: "It is an access token of the principal that started the job, limited to the unit of the job". The claim "does not add an action". This change narrows the token again. No ADR gives a job the force-unlock of the lock of a person. No conflict.
- **ADR 213 decision 10 (owner-tagged).** Current rule: this ADR, with ADR 241, 244 and 300 for this decision. It is about manual locks. Quote: "A force-unlock through a tool API removes only a lock of a tool, never a manual lock." It does not name a job. No conflict.
- **ADR 395 decision 1 (owner-tagged).** Current rule: this ADR. Quote: "A `deny` gate at `state.write` refuses a job-token write." The refusal of this change comes before the gate, and no gate can allow it. No conflict.
- **ADR 439 decision 1 (owner-tagged).** Current rule: this ADR. Quote: "The state lock stays until a person examines the infrastructure and releases the lock with an audited force-unlock." This change agrees with it.
- **ADR 462 decisions 6 and 9 (owner-tagged, accepted 2026-12-22; pull request #5888, not on main).** Quote (6): "A job acts only on what it started itself: its claim, its lock, its update lease and its upload." Quote (9): "The server answers 403 and writes a denied audit entry with the job ID. The text says what the job token lacks (and not the person), and gives one next step." This change does both for the lock of a workspace. The ADR names no error code. No conflict.
- **ADR 250 (decided by the owner).** Current rule: this ADR, with ADR 382, 396. The service and the two adapters each refuse alone, and each has its own test. No conflict.

## Open questions

none

The questions that were considered:

- Does a job need this case for a lock that a dead run left? No. A job that stopped names itself on its lock, so another job could not end that lock before this change either. A person ends it.
- 403 or 409? 403, for the lock of a person and for the lock of another job (ADR 462 decision 9). A wait does not help the job. The refusal of a request to take a lock does not change.
- Does the restore of a job need the case? No. The restore takes its own lock and ends it.

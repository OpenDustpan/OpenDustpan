## Context

The lock of a workspace stores the access token (`Lock.TokenID`) or the job (`Lock.JobID`) that took it through the TFE-compatible API. `Lock.TakenBy` compares a caller with them, and the unlock of the TFE API already uses it. The state writes compare the subject only.

## Decisions

1. **One domain rule.** `Lock.Bound` reports whether the lock stores a token or a job. `Workspace.refuseOtherBinding(holder, tokenID, jobID)` refuses a write of the holder subject under a bound lock when `Lock.TakenBy` does not match the caller. The error is `ErrLockTokenMismatch`, which matches `ErrLockedByOther`, so each adapter answers it as a lock conflict. A free workspace, a lock of another subject and a lock that is not bound give nil: the subject rule applies to them.
2. **The service reads the caller from the context.** The declare, the streamed write and the restore read `LockTokenFrom(ctx)` and `JobFrom(ctx)`. A caller that names no token passes the empty string, which never matches a stored ID, so it fails closed.
3. **The handlers check first.** The TFE state version create and the TFE restore answer 409 `workspace.locked` with the detail `Workspace <id> is locked by User <subject>` before the gates run. The HTTP backend answers 423 with the lock info. Each writes a denied `unit:write` entry with the reason `the lock was taken with another token or job`. Each passes the token of the caller to the service with `WithLockToken`, and writes the same entry when the service refuses with `ErrLockTokenMismatch`.
4. **The store does not change.** The declared version names the lock ID, and the store checks that lock again in the transaction. A lock ID names one acquisition, and its token and job do not change while it is held, so a binding that the service checked stays true at the store for that lock ID.

## Structure

No structure makes the bug class impossible without a change of the port signatures: the domain ports take the holder as a string, and the caller identity travels in the context. The guard is one domain function with a mutation test, and one handler function in each adapter with its own mutation test.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| TFE handler, state version create | `lockTakenByOtherToken` before the gates | `TestDeclareBindsTheLockToTheTokenThatTookIt`, `TestDeclareBindsTheLockToTheJobThatTookIt`, `TestLockRouteStoresTheCallerToken`, `TestLockRouteStoresTheCallerJob` (the service accepts each write) |
| TFE handler, restore | `lockTakenByOtherToken` before the gates | `TestRestoreUnderABoundLockNeedsItsTokenOrJob` |
| TFE handler, denial entry of a service refusal | `ErrLockTokenMismatch` is recorded | `TestDeclareAuditsTheBindingRefusalOfTheService`, `TestRestoreAuditsTheBindingRefusalOfTheService` |
| HTTP backend handler, streamed write | `lockTakenByOtherToken` before the gates | `TestStateWriteUnderABoundLockNeedsItsTokenOrJob`, `TestStateWriteAuditsTheBindingRefusalOfTheService` |
| Workspace service | `refuseOtherBinding` in the declare, the streamed write and the restore | `TestDeclareUnderABoundLockNeedsItsTokenOrJob`, `TestStreamedWriteUnderABoundLockNeedsItsTokenOrJob`, `TestRestoreUnderABoundLockNeedsItsTokenOrJob` |
| Store | The lock ID of the declared version | Existing: `A declare that skipped the gates keeps its lock` in the state write gate spec |

## Contract

- `func (l Lock) Bound() bool` in `pkg/workspace`: true when `l.TokenID` or `l.JobID` is set.
- The service methods `BeginState`, `BeginStateInCollection`, `WriteState`, `Restore` and `RestoreExpecting` keep their signatures. Each returns an error that matches `ErrLockTokenMismatch` and `ErrLockedByOther` for a write under a bound lock of another token or job.
- `POST /api/v2/workspaces/{id}/state-versions` and `POST /api/v2/state-versions/{state_version_id}/actions/restore`: 409, JSON:API error with the code `workspace.locked` and the detail `Workspace <id> is locked by User <subject>`. Action of the denied entry: `unit:write`.
- `POST /tofu/state/{namespace}/{workspace}?ID=<lock>`: 423 with the lock info JSON. Action of the denied entry: `unit:write`.
- OpenTofu output that the e2e step asserts: `Failed to save state`, `conflict`, `is locked by User`.

## Risks

- A client that runs two tokens of one person under one lock now fails. The docs page names the way out.
- The denial limiter writes the first refusal of one subject and action in a window and counts the others.

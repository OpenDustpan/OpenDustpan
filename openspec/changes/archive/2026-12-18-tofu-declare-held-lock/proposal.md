## Why

**Persona: platform engineer.** A platform engineer runs OpenTofu against a workspace with state-write gates and the unlocked-write switches on.

The TFE-compatible state version create decided "the caller holds the lock" from a read of the workspace, skipped the unlocked-write gates for that reason, and declared the version in a later transaction. A force-unlock between the read and the declare turned a write under a lock into an unlocked write that no gate checked. The service and the store compared only the subject of the holder, so a new lock of the same subject (another token, another job, or the same caller after a force-unlock) also passed.

## What Changes

- The TFE handler passes `Authority.HeldLockID`: the ID of the lock of the caller at which it skipped the gates.
- The service refuses the declare when the workspace no longer has that lock, held by the caller.
- The declared version names that lock, and the SQLite and PostgreSQL stores read the lock row in the declare transaction. A version that names a lock needs that lock ID and holder, also when it is marked as an unlocked write. An unlocked version is refused when another principal holds the lock.
- The handler writes a denied audit entry (`unit:write-unlocked`, reason "lock changed since the gate check") for a declare that skipped the gates and that the domain or the store refused for a lost lock.

No API shape changes. The CLI gets the same 409 as for any other lock refusal.

## Usability

The CLI reports the lock error and keeps its local state, as for any lost lock. The audit log names the refusal, so an operator can see why the write failed after a force-unlock.

## What main already does

- `internal/api/tfe/state_write.go`, `holdsLock`: binds the caller to the stored token or job of the lock.
- `pkg/workspace/workspace.go`, `heldBy`: compares the subject of the holder only.
- `internal/store/*/workspaces.go`, `checkFinalizeLock`: compares the lock ID and the holder at the finalize, not at the declare.

## ADR check

ADR 44 decision 5: "A write without the lock stays refused. ... A principal with the action `unit:write-unlocked` may write to an unlocked workspace." ADR 335 decision 3: "Such a write meets `state.write` before its transaction." The fix keeps both: a declare that skipped the gates never becomes an unlocked write. ADR 44 decision 9 ("The server makes no attempt to tell two clients with one token apart") is not changed: the check binds the lock acquisition, not the client.

## Open questions

none

The questions considered: whether the store needs the token of the caller (no: a lock ID names one acquisition, and the handler already bound that acquisition to the token or job), whether a refused declare of a caller that ran the gates needs a new audit entry (no: the gates wrote their own decision, and the refusal is a lock conflict), and whether the HTTP backend stream needs the same field (no: its stream names its lock ID, and the service already refuses another lock).

## Context

ADR 219 decision 4 asks for a stored record of a lock that turns a security switch off. The audit entry is that record. The write is one named function, `ipallow.RecordLock`, that the start and both create paths call. It is a declared step, not a side effect, and a row in `docs/reference/code-rules.md` lists it.

## Decisions

1. **Compare with the newest entry.** The function reads the newest entry of the action in the audit scope of the namespace and writes a new one only when the lock state differs. No entry counts as no lock, and `on` writes no entry when no earlier entry exists.
2. **One transaction, one entry.** The function uses `audit.ConditionalAppender` (the change `ip-allowlists-audit-append`), so two servers that start together write one entry.
3. **A recorder port on the handler.** `LockRecorder` has `RecordLock(ctx, namespace.Name) error`. `NewHandler` refuses a nil recorder (fail closed).
4. **After the create, not in it.** An error after a successful create is logged and audited, and it does not undo the create.

## Contract

| Item | Value |
| --- | --- |
| Action | NEW `ip-allowlist.lock-applied`, detail `state` of `off` or `on`. |
| `ipallow.RecordLock` | NEW; takes `audit.ConditionalAppender` and a fence source; a nil port is refused. |
| `server.Config.LockRecorder` | NEW field; the port `LockRecorder` of `internal/api/server`. |
| `docs/reference/code-rules.md` | NEW row for the step. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | A nil port is refused. | `RecordLock` with a nil port returns an error. |
| service | The read of the newest entry stops a second entry. | Two starts with the same lock give one entry. |
| HTTP handler | A nil recorder is refused. | `TestNewHandlerRefusesNilLockRecorder`. |
| HTTP handler | Both create paths call the recorder. | `TestNamespaceCreateRouteWritesLockEntry`, with and without the access service. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| entry after create | The recorder fails. | The next start writes the entry. | The namespace exists. The error is in the log and the audit log. |

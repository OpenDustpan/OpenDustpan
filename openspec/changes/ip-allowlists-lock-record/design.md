## Context

ADR 219 decision 4 asks for a stored record of a lock that turns a security switch off. The audit entry is that record. The write is one named function, `ipallow.RecordLock`, that the start and both create paths call. It is a declared step, not a side effect, and a row in `docs/reference/code-rules.md` lists it.

## Decisions

1. **Compare with the newest entry.** The function reads the newest entry of the action in the audit scope of the namespace and writes a new one only when the lock state differs. No entry counts as no lock, and `on` writes no entry when no earlier entry exists.
2. **One transaction, one entry.** The function uses `audit.ConditionalAppender` (the change `ip-allowlists-audit-append`), so two servers that start together write one entry.
3. **A recorder port on the handler.** `LockRecorder` has `RecordLock(ctx, namespace.Name) error`. A nil recorder fails at use: when a lock applies, the write stores nothing and writes the denial to the audit log (fail closed).
4. **In the create.** The entry is in the transaction of the create, through the creation ports of the change `ip-allowlists-audit-append`. A failed append rolls the create back.
5. **The start-time record is separate.** The installation-level WARN and the `@server` entry have no write to join. They run at each start, and the start also writes the entry of an existing namespace that has none. A start that finds the entry writes nothing.

## Contract

| Item | Value |
| --- | --- |
| Action | NEW `ip-allowlist.lock-applied`, detail `state` of `off` or `on`. |
| `ipallow.RecordLock` | NEW; the start calls it for each existing namespace; takes `audit.ConditionalAppender` and a fence source; a nil port is refused. |
| `ipallow.LockEntry` | NEW; builds the `audit.Conditional` for a new namespace; no audit port. |
| `server.Config.LockRecorder` | NEW field; the port `LockRecorder` of `internal/api/server`. |
| `server.Config.NamespaceRecorder` | NEW field of type `audit.NamespaceRecorder`; `pkg/dustpan` sets it from the namespace store. A nil value with a lock and no access service fails the create at use. |
| `access.Service.CreateNamespaceRecording` | NEW method; calls `access.RecordingCreator`; the old `CreateNamespace` stays. It builds its grant list with the same code as `CreateNamespace` (the creator grant and the housekeeping grants), so the two create paths cannot write different grants. |
| `access.RecordingCreator.CreateNamespaceWithGrantRecording` | CHANGED: takes the list of grants that the service builds, as `CreateNamespaceWithGrants` does after housekeeping-principals-install; renamed `CreateNamespaceWithGrantsRecording`. |
| `docs/reference/code-rules.md` | NEW row for the step. |

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| service | A nil port is refused. | `RecordLock` with a nil port returns an error. |
| service | The read of the newest entry stops a second entry. | Two starts with the same lock give one entry. |
| HTTP handler | A nil recorder is refused at use. | `TestNamespaceCreateRefusedWithoutLockRecorder`. |
| HTTP handler | Both create paths pass the entry in the transaction. | `TestNamespaceCreateWritesLockEntryInTransaction`, with and without the access service. |

## Failure modes

| Step | Failure | Retry | State after |
| --- | --- | --- | --- |
| entry in the create | The append fails. | Call the create again. | No namespace and no entry are stored. |

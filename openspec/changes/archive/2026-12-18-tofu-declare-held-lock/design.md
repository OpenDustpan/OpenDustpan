## Context

The TFE protocol sends no lock ID. The handler reads the workspace, decides that the caller holds the lock (`holdsLock`: subject, and the stored token or job of the lock), and skips the unlocked-write gates. The declare runs later, in its own transaction.

## Decisions

1. **The skip names the lock.** `Authority.HeldLockID` is the ID of the lock at which the gates were skipped. An empty value means that the gates ran. A lock ID names one acquisition: a force-unlock and a new lock, also by the same subject, give a new ID.
2. **The version names the lock.** When `HeldLockID` is set, the declared version carries it as its `LockID`, so the store checks the lock that the gates were skipped at, not the lock that the service read.
3. **A version that names a lock needs it.** The store checks the lock ID and the holder for each version that names a lock, also when it is marked as an unlocked write.

## Structure

One field (`HeldLockID`) replaces a flag and a separate read of the lock: the skip and the lock it depends on cannot differ. No structure removes the race between the read of the handler and the declare transaction, so the service and the store keep guards with removal tests.

## Contract

```go
type Authority struct {
    Allow      namespace.Overrides
    Record     func(Override) error
    HeldLockID string
}
```

`BeginState` and `BeginStateInCollection` return an error that wraps `workspace.ErrNotLocked` or `workspace.ErrLockedByOther` when `HeldLockID` is set and the workspace has no lock, another holder or another lock ID. `WorkspaceStore.CreateStateVersion` returns `workspace.ErrNotLocked` or `workspace.ErrLockedByOther` for a version whose lock is gone or changed (`pkg/store/storetest/workspaces.go`, `testCreateStateVersionLockChanged`).

## Layers

| Layer | Hostile input | Test |
| --- | --- | --- |
| Handler (`createStateVersion`) | a declare under the lock of the caller | `TestCreateStateVersionTellsTheDomainWhenGatesWereSkipped` |
| Service (`refuseLostLock`) | a lock gone, of another principal, or new for the same principal | `TestDeclareRefusedWhenTheLockChangedAfterTheGateDecision` |
| Store (`checkDeclareLock`) | a version that names a released, a retaken or a new lock, or a marked unlocked version that names a lock | `testCreateStateVersionLockChanged` |

## Denial entry

The handler writes one denied entry with the action `unit:write-unlocked` and the reason "lock changed since the gate check". `TestCreateStateVersionTellsTheDomainWhenGatesWereSkipped` reads it.

---
version: 1
---

Issue: #1100 (item 1, the OpenTofu lock request).

## Problem

The manual lock check of an OpenTofu lock request and the tool lock run in separate transactions. A manual lock that commits between the two is missed: OpenTofu takes its lock under a manual lock that already exists.

## Evidence

- `pkg/workspace/service.go` on main, `LockForJob` and `LockWithIDForJob`: "The manual lock check and the tool lock below run in separate transactions. A manual lock that commits between them is missed by this one request".
- `internal/store/{sqlite,postgres}/workspaces.go` on main, `saveWorkspaceRow`: no read of the manual locks.
- The conformance case `testToolLockIndependent` on main saves a new tool lock under a manual lock and expects success.

## Fix boundary

- `saveWorkspaceRow` of both dialects refuses a write that takes a new tool lock while a manual lock covers the workspace (on it, its collection or its namespace), in the transaction of the save, with `workspace.ErrLocked` and `manuallock.LockedError`. A phase of a job that started before the manual lock passes it (`workspace.LockPassFrom`). A write under a tool lock that the workspace holds already passes.
- The three lock requests of the workspace service (`LockForJob`, `LockForJobInCollection`, `LockWithIDForJob`) put the phase start of their job in the context with `workspace.WithLockPass`. The pass always comes from the service: a pass that the caller put in the context is replaced.
- `docs/guides/manual-locks.md` names the OpenTofu lock request among the checks that run in the transaction of the write.

Out of scope: the start of a Pulumi update (the same window, the next change for #1100), and item 4 of #1100.

## Check

- New conformance cases in `pkg/manuallock/manuallocktest/toollock.go` on both stores: a tool lock under a unit, collection and namespace lock is refused; the phase pass; a tool lock held before the manual lock keeps working. `testToolLockIndependent` takes the tool lock before the manual lock.
- `pkg/workspace/lock_pass_test.go`: each lock request gives the store the phase of its job, and a hostile pass in the context never reaches the store.

## ADR check

- **ADR 213 decision 10 (owner-tagged), changed by ADR 241 decision 10.** A running phase of a job passes a manual lock that came after the phase started; the check keeps that rule with `LockForPhase`. No conflict.
- **ADR 250 (owner-tagged).** The service and the store each refuse alone; each guard has a removal test. No conflict.

Open questions: none.

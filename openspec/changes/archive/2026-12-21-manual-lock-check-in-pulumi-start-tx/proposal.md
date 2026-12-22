---
version: 1
---

Issue: #1100 (item 1, the start of a Pulumi update).

## Problem

The manual lock check of the start of a Pulumi update and the start run in separate transactions. A manual lock that commits between the two is missed: `pulumi up` starts under a manual lock that already exists. The archived change `manual-lock-check-in-tofu-lock-tx` closed the same window for OpenTofu and named this one as the next.

## Evidence

- `pkg/stack/updates.go` on main, `StartBy`: "The manual lock check and the start of the update below run in separate transactions. A manual lock that commits between them is missed by this one request".
- `internal/store/{sqlite,postgres}/updates.go` on main, `StartUpdate`: no read of the manual locks.
- The new conformance case `an update start under a manual lock is refused in the start` fails when the read is removed from either store.

## Fix boundary

- `StartUpdate` of both dialects refuses a mutating update while a manual lock covers the stack (on it, its collection or its namespace), in the transaction of the start, with `stack.ErrUpdateConflict` and `manuallock.LockedError`. A phase of a job that started before the manual lock passes it (`stack.LockPassFrom`). A preview and a dry run write no state and pass.
- `Updates.StartBy` puts the phase start of its job in the context with `stack.WithLockPass`. `pulumi stack import` and the restore of an earlier version start through it. The pass always comes from the service: a pass that the caller put in the context is replaced.
- `docs/guides/manual-locks.md` names the start of a Pulumi update among the checks that run in the transaction of the write. Its section "Jobs" said that the server has no job store. The server has one, so the section now gives the rules as they are.
- Each start of a mutating update costs one more round trip. The three budgets of `internal/servertest/roundtrips_test.go` go up by 1.

Out of scope: the rename of a stack, which keeps its check in a transaction of its own.

## Check

- New conformance cases in `pkg/manuallock/manuallocktest/startupdate.go` on both stores: a start under a unit, collection and namespace lock is refused and changes nothing; the phase pass; a preview, a dry run and the save of a running update pass.
- `pkg/stack/lock_pass_test.go`: a start gives the store the phase of its job, and a hostile pass in the context never reaches the store.
- `start_lock_check_internal_test.go` in each store: a read of the manual locks that fails refuses the start.

## ADR check

- **ADR 213 decision 10 (owner-tagged).** Current rule: ADR 213, with ADR 241, 244, 265, 267, 271, 273, 286, 300, 309, 353, 405. Quote: "A lock request of a tool with the job token of a phase that started before the manual lock passes." The check keeps that rule with `LockForPhase`. No conflict.
- **ADR 250 (owner-tagged).** The service and the store each refuse alone; each guard has a removal test. No conflict.

## Open questions

none

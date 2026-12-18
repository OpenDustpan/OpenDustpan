---
version: 1
---

Issue: #3880.

## Why

**Persona: namespace administrator.** A workspace that no collection holds takes no lock and no state. Three gaps remain in the check of that rule:

1. `LockForJobInCollection` checks the membership on one read. `change()` reads the workspace again and the save compares only the revision. A removal from the collection that commits between the two reads is not seen.
2. The second `requireMember` call of the TFE-compatible lock handler, after a lost compare-and-swap, has no test: no fixture returns `ErrConcurrentModification`.
3. The OpenTofu HTTP backend handler calls `Placer.Require`, a separate round trip, in place of the membership of the read of the workspace.

## What Changes

- The lock write of `LockForJobInCollection` checks the membership on the read of its own write. The window is one read, not two. A removal between that read and the save is still not seen, because the save compares only the revision. The comment of the method says so.
- A test for the TFE-compatible handler returns `ErrConcurrentModification` once and a workspace that no collection holds at the next read. The handler answers 409 and calls the service one time.
- The OpenTofu HTTP backend handler checks `RequireEnabled` and the membership of the read of the workspace. It adds no round trip.

Out of scope: a store-level check of the membership in the transaction of the save.

Upgrade path: none.

## ADR check

No ADR decides this. The change keeps the rule of the spec `collections-placement`.

## Open questions

none

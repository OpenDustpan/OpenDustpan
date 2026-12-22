---
version: 1
---

Issue: #3664.

## Why

**Persona: namespace administrator.** A workspace that no collection holds takes no lock and no state. The OpenTofu HTTP backend handler checks the collection of a LOCK on the read of the workspace, and a test shows it. No test shows that a state POST of the same backend is refused for such a workspace. If a later change moves the check off the path of the POST, no test fails.

Evidence on main (3ce8086):

- `postState` (`internal/api/tofuhttp/state_write.go`) reads the workspace with `workspaceOf`. `workspaceOf` (`internal/api/tofuhttp/locks.go`) calls `requireCollection` on that read, with the membership of the read (`ws.InCollection`). The POST makes no separate read for the check.
- `rg -n '"LOCK"|MethodPost' internal/api/tofuhttp/collection_test.go` lists only LOCK requests. No test sends a POST to a workspace in no collection.

## What Changes

- A handler test sends a state POST, with and without a lock ID, to an existing workspace that no collection holds. It expects 409 with the move command, one denied audit entry, and no call of the state write.
- The test fake of the workspace service counts the calls of `WriteState`.
- The spec `collections-placement` gets a scenario for the state POST.

Fix boundary: a test and a spec scenario. The handler code does not change. A removal from the collection after the read of the POST is still not seen, as the comment of `requireCollection` says.

Upgrade path: none.

## ADR check

No ADR decides this. The change keeps the rule of the spec `collections-placement`: "A workspace in no collection takes no lock and no state."

## Open questions

none

Questions considered:

- Does the POST need its own check? No: the POST and the LOCK share `workspaceOf`, and the mutation run of the new test (remove `requireCollection` from the first read) fails both cases.
- Does the check add a read? No: it uses `ws.InCollection` of the read that the write uses.

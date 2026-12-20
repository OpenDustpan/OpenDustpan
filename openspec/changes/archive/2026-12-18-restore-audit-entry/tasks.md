## 1. Store ports and adapters

- [x] 1.1 Add `FinalizeRestore` to `workspace.StateStore` and `SaveUpdateWithEntry` to `stack.UpdateStore`, with `CheckRestoreEntry` for each tool.
- [x] 1.2 Implement both in the SQLite, PostgreSQL and storefault adapters, with the entry in the same transaction.
- [x] 1.3 Conformance cases: the entry commits with the restore, and a hostile entry or a stale fence writes nothing.

## 2. Services and handlers

- [x] 2.1 Check the template in the workspace and update services before any write.
- [x] 2.2 Carry the decision record ID in `stategate.Outcome`, and build the template in the TFE and Pulumi handlers.
- [x] 2.3 Service tests with a hostile template table and handler tests for the template and the gate decision.

## 3. Docs and e2e

- [x] 3.1 Describe the restore entries in `docs/guides/audit-log.md` and `docs/guides/state-versions.md`.
- [x] 3.2 E2e steps read the entry after the OpenTofu restore of the state versions guide and after the Pulumi restore of the state.write gate scenario.
- [x] 3.3 Mutation check of each guard.

## 1. Gate

- [x] 1.1 Accept the operation `state-import` in `StateChange.validate`, with an empty current version for the first state. Check: `TestStateWriteFactsOfAFirstState` and the new rows of `TestStateWriteFactsChecksTheChangeAgain` pass, and fail when a rule is removed.

## 2. Stack

- [x] 2.1 Add the read of the change in `internal/stackchange`, with the bounds of depth and resources. Check: `TestReadImportChange`, `TestReadRestoreChange` and `TestReadChangeFailsClosed` pass, and fail when a bound or a check of a repeated member is removed.
- [x] 2.2 Add `Updates.StoredState`, `ImportExpecting` and `RestoreExpecting`. Check: `TestStoredState`, `TestImportExpecting` and `TestRestoreExpecting` pass, and fail when the expected state is ignored.
- [x] 2.3 Check the expected state in the transaction of the checkpoint write, in both stores. Check: the store conformance case "a checkpoint that expects a state replaces only that state" passes on SQLite and PostgreSQL, and fails when the store ignores it.

## 3. HTTP adapter

- [x] 3.1 Give the gates the change of an import and of a restore, and write only over that state. Check: the tests of `internal/api/pulumi/statechange_test.go` pass, and fail when the deadline, the memory budget, the refusal of an unread state or the expected state is removed.

## 4. Settings, docs and e2e

- [x] 4.1 Declare `gates.stateFacts.maxCheckpointBytes`. Check: `TestStateFactsBoundSettings` and `TestStateFactsBoundOfACheckpointIsTheOneInUse` pass.
- [x] 4.2 Update `docs/guides/state-write-gates.md`, `docs/reference/settings-api.md` and RFC 119. Check: `make docs-lint` passes.
- [x] 4.3 E2e step `removedResourceGate` with the real Pulumi CLI. Check: `go test -tags e2e -run TestCLIs ./e2e/` passes on SQLite and PostgreSQL.

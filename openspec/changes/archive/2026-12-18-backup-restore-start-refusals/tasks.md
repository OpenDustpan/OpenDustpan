## 1. Codes and handlers

- [x] 1.1 Add `backup.already-running` and `restore.already-running` to the catalog and regenerate the API description and the clients.
- [x] 1.2 Name the running backup or restore in the 409 of a second start.
- [x] 1.3 Write an audit entry for each refused restore start.

## 2. CLI and docs

- [x] 2.1 Make the CLI read the code and print the state read, not a rerun.
- [x] 2.2 Update the backup and restore guide.

## 3. Checks

- [x] 3.1 Handler tests for the codes and for each refusal class, with a mutation check.
- [x] 3.2 CLI test with a hostile ID.

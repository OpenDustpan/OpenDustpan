## 1. Failing tests

- [x] 1.1 Add the conformance cases of the place of `job.ArtifactKeyStore` and of the walk to `jobtest`, and run them on the memory store.
- [x] 1.2 Add the internal test of the walk over four runs and the hostile table of bad places.

## 2. Implementation

- [x] 2.1 Add the place methods to `job.ArtifactKeyStore`, `job.ValidID` and the walk pass.
- [x] 2.2 Add the table to the baseline of each dialect, the queries, and the adapters of SQLite and PostgreSQL.
- [x] 2.3 Leave the table out of a backup and empty it in a restore.
- [x] 2.4 Wire the port into the sweep of the server.
- [x] 2.5 Describe the walk in `docs/reference/write-attempts.md`.

## 3. Check

- [x] 3.1 Each check of a place fails a test when removed.
- [x] 3.2 The conformance suite passes on SQLite and PostgreSQL.
- [x] 3.3 `make test-changed` passes.

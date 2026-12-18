## 1. Schema and queries

- [x] 1.1 Make `principals.namespace` nullable with a foreign key in the baseline of each dialect.
- [x] 1.2 Update the queries of both stores to read, write and compare the NULL namespace. Run `make generate`.
- [x] 1.3 Read a NULL namespace as the installation in the checks of a staged backup and of a restore.

## 2. Tests

- [x] 2.1 Add a test of each dialect that sends a hostile row to the database.
- [x] 2.2 Add a conformance row for the namespace of a principal.
- [x] 2.3 Fix the tests that wrote an empty namespace to the column.

## 3. Checks

- [x] 3.1 Run `make test-changed` and the store packages with `-run` filters.

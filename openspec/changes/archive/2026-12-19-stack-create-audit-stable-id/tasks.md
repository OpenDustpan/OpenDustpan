## 1. Stable ID

- [x] 1.1 Set the stack ID on the create entry in `pkg/stack/stack.go`. Check: `TestCreatePlacedEntryNamesTheStackID` fails when the line is removed.
- [x] 1.2 Set it in `CreateStackPlaced` of `internal/store/sqlite/sqlite.go` and `internal/store/postgres/postgres.go`. Check: the case "a placed stack create appends one entry and a refused one none" in `pkg/collection/collectiontest/suite.go` passes on both stores and fails when either line is removed.

## 2. Docs

- [x] 2.1 Name the create and tags entries in `docs/guides/collections-and-placement.md`. Check: `make docs-lint`.

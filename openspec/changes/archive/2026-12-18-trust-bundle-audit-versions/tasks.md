## 1. Store

- [x] 1.1 Build the changes from the plan in `internal/store/trustrulestore/bundle.go`. Check: `TestPlanChangesNameEachVersion` fails when the active or the retired change is removed.
- [x] 1.2 Add the changes in the transaction of a save, a rotate and a delete in `internal/store/sqlite/trustbundles.go` and `internal/store/postgres/trustbundles.go`. Check: the conformance case `BundleEntriesNameEachVersionThatAWriteMadeRetiredOrDeleted` in `pkg/trustrule/trustruletest/bundle_cases.go` (6 saves, a rotate, a delete) passes on SQLite and PostgreSQL and fails when either append is removed.

## 2. Docs

- [x] 2.1 Describe the changes in `docs/reference/trust-rules-api.md`. Check: `make docs-lint`.

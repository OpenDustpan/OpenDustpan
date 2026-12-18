## 1. Change

- [x] 1.1 Add the step by status in `internal/cli/collection.go`. Check: the 403 and 404 rows of `internal/cli/runner_pools_test.go`.
- [x] 1.2 The other callers of the helper (collection, placement, registry) use it through `checkInventoryAnswer`, so they get the same text.

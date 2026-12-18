## 1. Failing tests

- [x] 1.1 Add the conformance case `sweeps: a target made again with the same name takes over no sweep` in `internal/unmanaged/unmanagedtest/scans.go`. Check: the case fails when the store stores no target ID.

## 2. Implementation

- [x] 2.1 Add `id` to `unmanaged_targets` and `target_id` to `unmanaged_scans` in the baseline of each dialect.
- [x] 2.2 Match by ID in the queries of both dialects and regenerate with `make generate`.
- [x] 2.3 Make the ID in `CreateTarget` and store it with each sweep in both adapters.
- [x] 2.4 Add both columns to the backup of both dialects and to the portable description.
- [x] 2.5 Update the reference adapter of the conformance suite.

## 3. Check

- [x] 3.1 `make test-changed` and the store tests pass on both dialects.

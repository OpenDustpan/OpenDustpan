## 1. Failing tests

- [x] 1.1 `TestSlowRestoreSwapKeepsItsClaim` (SQLite): a swap held after the first pass for longer than the lease keeps its claim and runs once.
- [x] 1.2 `TestSlowRestoreSwapKeepsItsClaim/after_the_first_pass_of_the_copy` (PostgreSQL): the same before the lock of the control tables.
- [x] 1.3 `TestKeepControlTablesCopiesTheChangesOfTheFirstPass` (PostgreSQL) and `TestRestoreSwapCopiesTheChangesOfTheFirstPass` (SQLite): live rows that change after the first pass reach the restored data.
- [x] 1.4 `TestRestoreSwapStopsAtRollbackLimit` and `TestRestoreSwapSucceedsBelowRollbackLimit` (service).
- [x] 1.5 Conformance cases of `CountRestoreSwap`: the count and its limit, the fence, and the refused input.

## 2. Implementation

- [x] 2.1 Two-pass copy of the durable operations and steps on PostgreSQL and SQLite.
- [x] 2.2 The column `swap_tries` in the baseline of each dialect, the queries and the port method `RestoreOperations.CountRestoreSwap`.
- [x] 2.3 The swap step counts its try and ends the restore failed with `ErrSwapRollbackLimit` at the limit.
- [x] 2.4 The restore guide section on a lost claim and the limit.

## 3. Check

- [x] 3.1 Each new guard fails a test when removed.
- [x] 3.2 `make test-changed` passes.

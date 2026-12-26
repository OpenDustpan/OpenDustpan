## 0. Confirm against the code first

- [x] 0.1 Compare each fact with main. Check: the proposal lists each difference.

## 1. Tests

- [x] 1.1 One warning after 500 ms, and none before. Check: `TestSwapWaitLogsOnce` and `TestSwapWaitThreshold`.
- [x] 1.2 New reads do not wait for the long read while the swap waits. Check: `TestSwapNonQueueBound`. Main had the behavior before the test, so the test had no failure on main.
- [x] 1.3 Labels of a unit page in one statement, with no labels and with labels. Check: `TestQueryUnitsLabelsOneStatement`.
- [x] 1.4 A conflict at begin and at a read maps to `ErrUnavailable`. Check: `TestStateAtEachReadMapsConflict`, with one case for each read, `TestStateAtConflictMapsUnavailable` and `TestStateAtReportsReadConflictAsUnavailable`. Main had the behavior before the test, so the test had no failure on main.

## 2. Side effects

- [x] 2.1 This version changes no request flow; #5619 updated the budgets of a restore. It adds a test and changes no other code.

## 3. Definition of done

- [x] 3.1 The four parts and the guide text are on main. Check: the tests of section 1 pass and `make docs-lint` passes.

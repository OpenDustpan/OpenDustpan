## 1. Helper

- [x] 1.1 Add `internal/stucktest` with `Limit`, `Deadline`, `Start` and `Receive`, and its tests.
- [x] 1.2 Remove `storetest.StuckTestLimit` and regenerate the SDK surface.

## 2. Waits

- [x] 2.1 `waitForDropSchema` and `waitForSwap` poll until a `stucktest` deadline.
- [x] 2.2 `staleFinish` polls until a `stucktest` deadline.
- [x] 2.3 The gate rig holds one deadline for all its waits, in place of `gateWait`.
- [x] 2.4 `WaitForLockWaiters` and `CancelLockWaiterForTest` end at a `stucktest` deadline, in place of `lockWaitLimit`.
- [x] 2.5 `checkRecovered` shares one deadline between its two waits.

## 3. Check

- [x] 3.1 The affected store tests pass several times on a loaded machine (counts in the pull request).
- [x] 3.2 `golangci-lint run` and `make test-changed` pass.

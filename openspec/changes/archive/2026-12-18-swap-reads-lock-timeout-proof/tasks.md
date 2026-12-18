## 1. Deterministic swap read tests

- [x] 1.1 Run each new read of `checkSwapDoesNotQueueReads` with a server lock timeout on its own connection, and remove the client clock bound (`internal/store/postgres/snapshot_swap_internal_test.go`). Check: `go test -race -run 'TestSwapWaitingForLongReadDoesNotStopNewReads|TestSwapNonQueueBound' ./internal/store/postgres/` passes with PostgreSQL 18.
- [x] 1.2 Show that the test still fails when the swap queues new reads. Check: with an attempt of the swap that has `lock_timeout` 0, all 3 cases fail with SQLSTATE 55P03.
- [x] 1.3 Show that a stall of the test process does not change the result. Check: with SIGSTOP for 600 ms in each second, 0 of 60 cases fail; before the change, 28 of 60 failed.

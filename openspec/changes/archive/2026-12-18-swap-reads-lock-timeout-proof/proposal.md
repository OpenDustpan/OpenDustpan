Issue: #5306.

## Why

**Persona: Embedder.** An embedder who changes the restore swap of the PostgreSQL store runs `TestSwapWaitingForLongReadDoesNotStopNewReads` and `TestSwapNonQueueBound`. Both tests failed on loaded CI runners on changes that do not touch this code:

```
snapshot_swap_internal_test.go:298: short read sequence took 514.401936ms while the swap waits, want at most 500ms
swap_bound_test.go:21: short read sequence took 500.30292ms while the swap waits, want at most 500ms
```

The tests must prove that a swap that waits for a long read does not make new reads wait for that long read (no lock queue). They measured five reads with a clock on the client and a bound of 500 ms. A stall of the test process counts in that measurement, so the tests measured the runner, not the lock queue.

## What Changes

- Each new read of the test runs on a connection of its own, with `lock_timeout` set to 50 times the swap lock timeout (5 s). The server measures only the lock wait of the read. The read uses the snapshot options of the store.
- The client clock bound of 500 ms and its context deadline go away.
- The order of the test stays: the long read holds the lock, the swap waits, the new reads run and end, the swap has not ended, the long read ends, the swap succeeds.
- A swap that queues new reads makes them wait until the long read ends. The test keeps the long read open until all the new reads end, so the lock timeout of the read fires at any value.

No product code changes.

## Evidence

- CPU load alone did not reproduce the failure on this machine: before and after the change, 3 parallel runs of `-race -count=50` under 16 CPU spinners passed 600 of 600 cases.
- Before, with the test process stopped for 600 ms in each second (SIGSTOP and SIGCONT), `-race -count=20`: 28 of 60 cases failed (the bound of 500 ms or its context deadline).
- After, the same stops: 0 of 60 failed.
- Mutation: an attempt of the swap with `lock_timeout` 0 (it waits with no limit and queues readers). Each of the 3 cases fails with `short read waited for the swap lock for more than 5s while the swap waits: ERROR: canceling statement due to lock timeout (SQLSTATE 55P03)`.

## ADR check

No ADR or RFC speaks about the tests of the swap lock. The change keeps the rules of the root `CLAUDE.md` for tests: no skip, no retry, and no wall-clock assertion. Conflict: none.

## Open questions

none. Questions that were considered:

- Is 5 s a new wall-clock bound? No. The server counts only the time that the read waits for a lock. A queued read waits until the long read ends, which the test holds open, so it fails at any value.
- Does the session setting leak into other tests? No. The connection closes after the read, and the pool does not use it again.

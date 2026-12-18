Issue: #3690.

## Why

**Persona: Embedder.** An embedder who changes the restore path runs `TestRoundTripsOfRestoreWithSwapConflict`. The test failed on a loaded runner with 1740 round trips, want 1688. The test forces one failed swap. On a loaded machine, a transaction of the runner of durable operations can end a later attempt of the swap in the same way, so the number of attempts is not fixed. Each failed attempt adds 52 round trips (`swapRetryTrips`), so 1740 is 1636 + 2 x 52.

## What Changes

- The test counts the attempts of the swap step (`swapAttempts`) and expects `want + (attempts - 1) x swapRetryTrips`.
- The test fails when the restore made fewer than 2 attempts, because then the forced conflict did not fail the swap.
- `TestSwapAttempts` checks the count of attempts on fixed round trips.

No product code changes.

## Evidence

- Root cause: the doc comment of `withoutSwapRetries` states that the overlap of a runner transaction with the swap depends on the timing of the machine. The hook of the test is one-shot, so it forces the first failure only.
- Before: `TestRoundTripsOfRestoreWithSwapConflict -count=40` under 6 CPU spinners passed 40 of 40 on this machine. The failure of the issue did not reproduce, as the issue says. The change removes the fixed count, which is the cause.

## ADR check

No ADR or RFC speaks about this behavior. Conflict: none.

## Open questions

none

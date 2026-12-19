## 1. Cache

- [x] 1.1 Keep up to 256 prepared statements on each SQLite connection, by query text, in the guarded driver wrapper.
- [x] 1.2 Hand a kept statement to one caller at a time; a second prepare of the same text gets its own statement.
- [x] 1.3 Reset the statement and clear its bindings when database/sql closes it, with a defense-in-depth comment; evict and finalize it when the reset fails.
- [x] 1.4 Finalize every kept statement at the close of the connection.

## 2. Tests

- [x] 2.1 A hostile table for the cache: bindings of a call before, a statement in use, a failed step, the bound, a second close, a binding past the driver, a statement left in a step.
- [x] 2.2 A mutation check for each guard, in the pull request.
- [x] 2.3 The whole `internal/store/sqlite` package passes under `-race`.

## 3. Numbers

- [x] 3.1 `BenchmarkCheckpointSaveFull1000`, `Full3000`, `Delta1000` and `Delta3000` before and after, with benchstat in the pull request.

---
version: 1
---

Issue: #2207.

## Why

**Persona: operator of a SQLite installation with many small writes** (the case that the issue names: "SQLite installations with many small writes, and the seed time of large imports"). Each Pulumi checkpoint save runs about a dozen statements. The issue measured `BenchmarkCheckpointSaveFull1000` at 154 µs against 105 µs at an older commit, and suspected the parse of the minimum binary versions in `checkWritable`.

A CPU profile of the benchmark on main (`3ce8086`) gives 44.6% of the save to `guardedConn.prepareNamed` (the SQLite compile of the text of each statement) and 7.4% to the whole of `checkWritable`; the version parse does not show. The ncruces driver implements no `QueryerContext` (`driver.go` of v0.38.2 lists `ExecContext` and `PrepareContext` only, and `ExecContext` answers `driver.ErrSkip` for a call with arguments), so database/sql prepares and closes each statement on each call.

## What Changes

- The guarded driver connection keeps up to 256 prepared statements by query text and reuses them. A kept statement serves one caller at a time; a second prepare of the same text gets its own statement.
- The close of a kept statement resets it and clears its bindings (defense in depth: the driver does both too) and hands it back. A failed reset evicts and finalizes it. A second close does nothing. The close of the connection finalizes every kept statement.
- No change to the check of the minimum binary versions: it runs on every checked write as before.

Out of scope: a cache of the parse of the minimum versions (the profile shows no cost); the PostgreSQL store (pgx keeps its own statement cache).

Upgrade path: none. No change of the schema, the API or a stored value.

## ADR check

- ADR 415 (the SQLite store uses the ncruces driver, owner): "The port does not make a bind less strict to pass a test." The cache does not change a bind: each call binds its own arguments, and the release clears the bindings. "Each busy wait has a limit, and `translate` maps busy and locked to `storeerr.Busy`": every error of a kept statement goes through `translate` as before. No conflict.
- ADR 3 (SQL persistence for each dialect): the change is inside the SQLite adapter. No conflict.

## Open questions

none

Questions considered: sqlc prepared queries at Open (refused: it prepares every query of the file on each connection at the start, more than a thousand, also for the paths that never run); an unbounded cache (refused: a dynamic query text could grow it without end; 256 holds the hot paths); keep a statement whose step failed (allowed: when the reset of the release fails, the statement leaves the cache; when it passes, the statement is clean, and a test proves that the next call runs with new values).

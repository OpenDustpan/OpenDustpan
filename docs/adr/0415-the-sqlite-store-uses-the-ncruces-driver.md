# 415. The SQLite store uses the ncruces driver

Status: accepted · 2026-12-06. Records a decision of the project owner of 6 December 2026 on [RFC 140](../rfc/0140-sqlite-driver.md)

Changes:

- Extends ADR 3: the pure-Go driver of SQLite is `github.com/ncruces/go-sqlite3`. The decision of ADR 3 that SQLite has no cgo stays.

## Context

The SQLite store (`internal/store/sqlite`) used `modernc.org/sqlite`. Its C library, `modernc.org/libc`, has one process-wide mutex for each memory allocation. So all connections of all stores in a process wait on one lock. RFC 140 gives the source lines.

RFC 140 measured the driver `github.com/ncruces/go-sqlite3` against `modernc.org/sqlite`, on macOS and on Linux. RFC 140 has the tables. Some figures from the Linux measurement, on 4 CPUs:

- The whole package `internal/store/sqlite` took 83.3 s in place of 148.3 s. Under `-race`, it took 1076.7 s in place of 1861.9 s.
- Under `-race`, the restore conformance suite took 344.1 s in place of 525.8 s.
- One open store under load used 42.9 to 45.1 MB in place of 59.6 to 61.3 MB. Without `-race`, the test packages used a little more peak memory (343 MB in place of 331 MB for the whole package).
- On macOS, the mutex contention of the restore suite went from 1661 s to 91 s.

ncruces v0.38.0 has no cgo. Each connection has its own module instance and its own memory, so the connections share no allocator lock.

## Decision

1. **The driver (owner, 2026-12-06).** The SQLite store uses `github.com/ncruces/go-sqlite3` in place of `modernc.org/sqlite`. This is option B of RFC 140.
2. **The dependency (owner, 2026-12-05).** The owner approved `github.com/ncruces/go-sqlite3` v0.38.0 and its indirect modules `github.com/ncruces/go-sqlite3-wasm/v6` and `github.com/ncruces/julianday`.
3. **No build-time choice.** One driver only. No build tag and no setting selects a driver. No tag has shipped a SQLite database, so a revert of this decision needs no upgrade code.
4. **What the port keeps.** The rules of RFC 140, section "The 3 failure classes, and what a port must keep", apply:
   - Each busy wait has a limit, and `translate` maps busy and locked to `storeerr.Busy` with the driver error as the cause.
   - Each file mode check stays with its defense-in-depth comment. A new database file, `-wal` file and `-shm` file has mode 0600 whatever the umask. A test proves it with umask 022.
   - The port does not make a bind less strict to pass a test.
   - The port does not import `github.com/ncruces/go-sqlite3/embed`.
5. **The order.** The order of the recommendation of RFC 140 applies. The other packages that register or name the driver change in a separate pull request. That pull request removes the modernc modules with `go mod tidy`. The `checkptr` exception for `modernc.org/...` goes only if a measurement supports it.

## Consequences

- One SQLite engine in the module, after the second pull request.
- The translated SQLite is a 4.7 MB generated Go file that we do not maintain. The SQLite version and its update rhythm follow the ncruces maintainer.
- The ncruces VFS has separate lock code for Linux and for macOS. CI must pass on both platforms.
- The backup format and the SQLite file format do not change.

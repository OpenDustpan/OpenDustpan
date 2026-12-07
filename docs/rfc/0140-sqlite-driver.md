---
rfc: 140
title: The SQLite driver of the SQLite store
status: accepted
created: 2026-12-05
---

# RFC 140. The SQLite driver of the SQLite store

Status: accepted. The project owner accepted this RFC on 2026-12-06 as [ADR 415](../adr/0415-the-sqlite-store-uses-the-ncruces-driver.md). See "Outcome".

## Problem

The SQLite store (`internal/store/sqlite`) uses the driver `modernc.org/sqlite` v1.62.0. That driver is the C code of SQLite, translated to Go. Its C library, `modernc.org/libc` v1.80.1, has one process-wide mutex for memory allocation.

- `modernc.org/libc@v1.80.1/libc_musl.go:152`: `allocatorMu sync.Mutex`.
- `modernc.org/libc@v1.80.1/mem_musl.go:30`: `Xmalloc` calls `allocatorMu.Lock()` for each allocation.

So each connection of each store in the process waits on the same lock for each allocation. Tests that run in parallel, and a server with many readers, share that lock.

The owner measured it in draft PR #4722 (branch `wip/sqlite-ncruces-driver`, head `a6bfa65ec`). Under `-race`, the mutex profile of `TestRestoreConformance` showed 1661 s of contention. 99% of it was under `Xmalloc`. A higher `-parallel` value did not make the suite faster.

The driver also has a second cost in CI. The `Makefile` turns off `checkptr` for `modernc.org/...` under `-race` (`RACE_TEST_FLAGS`). Its comment says the checks "took about 30% of the CPU of the SQLite store tests". The cost of that flag: `checkptr` does not examine the unsafe pointer code of the driver.

The question: does the SQLite store keep `modernc.org/sqlite`, or does it change to `github.com/ncruces/go-sqlite3`?

## The benchmark

Draft PR #4722 changes the driver of `internal/store/sqlite` only, with the smallest change that builds. Other packages keep `modernc.org/sqlite`. The text below is copied from the PR body.

All runs: macOS, 10 cores, `-race -gcflags='modernc.org/...=-d=checkptr=0' -parallel 16 -count=1`, `umask 077` (see the file mode difference below).

| Run | modernc (main) | ncruces |
| --- | --- | --- |
| `TestRestoreConformance`, disk | 178 s | 149 s |
| `TestRestoreConformance`, RAM disk | 151 s | 94 s |
| `TestRestoreConformance`, `-parallel 64`, disk | 183 s | 151 s |
| mutex contention of the restore suite | 1661 s | 91 s |
| whole package, RAM disk | 605 s, pass | 331 s, 10 of 495 tests fail |

No data race was reported in the ncruces runs. With ncruces, the CPU profile shows file system calls as the largest part (29%), which is why the RAM disk helps it more.

The benchmark ran on ncruces v0.38.2; this branch pins v0.38.0 (2026-11-21), the newest version that is 14 days old today, for the module age gate.

What the numbers show, and what they do not show:

- On disk, the restore suite took 16% less time (178 s to 149 s). On a RAM disk it took 38% less time (151 s to 94 s).
- The whole package took 45% less time on a RAM disk (605 s to 331 s). 10 tests failed in that run, so this number is not final.
- All runs were on macOS. CI runs on Linux. Nobody has measured Linux yet.
- The runs measure the tests under `-race`. They do not measure a production server without `-race`.
- The runs do not measure memory. The ncruces README says: "Because each database connection executes within a Wasm sandboxed environment, memory usage will be higher than alternatives."

## The Linux measurement

This measurement is step 2 of the recommendation. It ran on Linux, on a machine with 4 CPUs (`nproc`) and 15 GB of RAM, with `-test.parallel=16`. It compares main at `7744c2c62` with the ncruces port at `64adf3a53` (draft PR #4880).

Wall time is the median of 3 runs. For the whole package with `-race`, it is the mean of 2 runs. Memory is the peak memory of the test process.

| Run | modernc (main) | ncruces (port) |
| --- | --- | --- |
| `TestRestoreConformance`, `-race` | 525.8 s, 610 MB | 344.1 s, 515 MB |
| `TestRestoreConformance` | 41.2 s, 203 MB | 27.5 s, 227 MB |
| whole package | 148.3 s, 331 MB | 83.3 s, 343 MB |
| whole package, `-race` | 1861.9 s, 1.93 GB | 1076.7 s, 1.60 GB |

The memory of one open store with its read pool, as the peak of 2 runs. The load is 32 goroutines that each call `ListStacks` 200 times.

| State | modernc (main) | ncruces (port) |
| --- | --- | --- |
| idle | 33.8 to 35.3 MB | 33.2 to 33.9 MB |
| under load | 59.6 to 61.3 MB | 42.9 to 45.1 MB |

The CI job `store-sqlite-shard`:

| Branch | Wall time |
| --- | --- |
| ncruces (port) | 266 s, 358 s and 293 s (median 293 s) |
| modernc (main) | median 358 s, range 237 to 489 s, over 18 jobs of 4 recent runs |

The CI figures come from shared runners. Each port figure is one run. Other jobs on the same runners can change the time of a job, so these figures are less exact than the figures above.

What the numbers show:

- With and without `-race`, the port took less wall time in each run above.
- Without `-race`, the port used more peak memory in the restore suite (227 MB against 203 MB) and in the whole package (343 MB against 331 MB). With `-race`, and in one store under load, it used less.

## What ncruces v0.38.0 is

Read from the Go module proxy with `go mod download -json github.com/ncruces/go-sqlite3@v0.38.0`. The proxy gives the tag time `2026-11-21T00:27:46Z`.

- The README says: "Go module `github.com/ncruces/go-sqlite3` is a `cgo`-free SQLite wrapper."
- It "wraps a Wasm build of SQLite, and uses wasm2go to translate it to Go."
- It does not use wazero. No file of `go-sqlite3@v0.38.0` or of `go-sqlite3-wasm/v6@v6.7.35401` imports wazero. No file has `import "C"` or a `cgo` build tag.
- The translated SQLite is one generated file, `go-sqlite3-wasm/v6@v6.7.35401/sqlite3.go` (4.7 MB). Its first line is `// Code generated by wasm2go v0.4.22. DO NOT EDIT.` It imports `unsafe`.
- Each connection has its own module instance and its own linear memory (`New` makes a `Module` with its own `memory`). So the connections share no allocator lock.
- The package `github.com/ncruces/go-sqlite3/embed` is deprecated in v0.38.0. Its `init` function prints a line to standard error: `If you're reading this, you're unnecessarily importing github.com/ncruces/go-sqlite3/embed.` Draft PR #4722 imports it. A port must not import it.

The `require` block of `go-sqlite3@v0.38.0/go.mod`:

```text
require (
	github.com/ncruces/go-sqlite3-wasm/v6 v6.7.35401
	github.com/ncruces/julianday v1.0.0
	github.com/ncruces/sort v1.0.3
	github.com/ncruces/wbt v1.0.0
	golang.org/x/sys v0.50.0
)
```

`ncruces/sort` and `ncruces/wbt` are imported only by `vfs/mvcc`, `ext/approx` and `ext/stats`. The store does not import these packages, so the go.mod diff of the PR does not list them.

## The new modules

The go.mod diff of draft PR #4722 adds three modules. The licenses were read from the `LICENSE` file of each module at that version.

| Module | Version | In go.mod | License |
| --- | --- | --- | --- |
| `github.com/ncruces/go-sqlite3` | v0.38.0 | direct | MIT |
| `github.com/ncruces/go-sqlite3-wasm/v6` | v6.7.35401 | indirect | MIT No Attribution (MIT-0) for the wrapper code. Its README says: "the original authors retain copyright and the original licenses remain in effect" for the translated code. SQLite itself is in the public domain. |
| `github.com/ncruces/julianday` | v1.0.0 | indirect | MIT |

Dependency approved (owner, 2026-12-05). The owner approved `github.com/ncruces/go-sqlite3` v0.38.0 and its indirect modules `go-sqlite3-wasm/v6` and `julianday` in the product manager session.

`golang.org/x/sys` v0.50.0 is already in go.mod. `github.com/ncruces/go-strftime` is already in go.mod, as an indirect dependency of the modernc driver.

If all packages change, these modules leave go.mod, unless another module needs them: `modernc.org/sqlite`, `modernc.org/libc`, `modernc.org/mathutil`, `modernc.org/memory`, `github.com/remyoudompheng/bigfft` and possibly `github.com/dustin/go-humanize`, `github.com/google/uuid`, `github.com/mattn/go-isatty` and `github.com/ncruces/go-strftime`. `go mod tidy` gives the exact list.

`make trivy` and `make licenses` must pass with the new modules. The license gate (`scripts/trivy-license-gate.py`) has no rule that names MIT-0. A run of `make trivy` shows how it classifies MIT-0.

## Who uses the modernc driver today

`rg -l modernc.org --type go` finds these packages:

- `internal/store/sqlite` (8 files): the store.
- `internal/store/baseline` and `internal/api/notifications`: test files that register the driver.
- `e2e`: the end-to-end suite registers the driver.
- `pkg/jobproxy`, `pkg/launcher`, `pkg/launcher/proxy`, `cmd/dustpan-launcher`: `deps_test.go` files that name `modernc.org/sqlite` in a list of packages that must not be linked.

A full switch changes all of them. A switch of the store only keeps two SQLite engines in the module and in the test binaries.

## The 3 failure classes, and what a port must keep

The text in quotes is from the PR body. The analysis after each quote is from this RFC.

### Busy handling (7 tests)

"the WAL guard tests (`TestWALGuardBusy*`, `TestBackupWithLargeWAL`) and `TestTranslate` get `database is locked` at once instead of a wait: the busy timeout or the lock behavior of the driver differs, and the translation of a busy error does not keep the driver error."

What the store does today:

- `openDatabase` sets `_pragma=busy_timeout(10000)` and `_txlock=immediate` in the DSN. Both drivers read the same DSN form, so the DSN does not change.
- The WAL guard sets `PRAGMA busy_timeout` on one connection, and sets it back after the truncate.
- `translate` in `unavailable.go` is "the one place where this adapter makes that call". It maps the primary codes `SQLITE_BUSY` and `SQLITE_LOCKED` to `storeerr.Busy`, and keeps the driver error as the cause.

What a port must keep:

1. Each busy wait has a limit, and the limit is the busy timeout of the connection. An error of the busy class comes only after the whole limit.
2. `translate` maps busy and locked to `storeerr.Busy`, and the cause stays reachable with `errors.As`. No other code parses a driver code (ADR 274 decision 8).
3. The tests of the WAL guard and `TestTranslate` pass with no change to a case.

A cause to examine first: the busy wait of ncruces (`Xgo_busy_timeout` in `conn.go`) stops when the interrupt context of the connection is done. It also sleeps a random time of about 2 ms. The guard and the timeout must agree with this behavior. This RFC did not confirm the cause.

### File modes (2 tests)

"`TestOpenAllowWideFileModeWarnsForSidecarFilesThatSQLiteMakes` and `TestOpenDatabaseRefusesHostileFiles`: ncruces makes the database and its sidecar files itself with other modes (0644 without the umask). This is security code; a port must keep each check."

What the store does today: `Open` makes the database file with mode 0600 before SQLite opens it. A comment in `sqlite.go` says: "The file gets mode 0600 before SQLite opens it, so the file and the -wal and -shm files that SQLite copies the mode to never have a wider mode." The C SQLite of modernc copies the mode of the database file to the `-wal` and `-shm` files.

What ncruces does: its Go VFS opens files with `os.OpenFile(name.String(), oflags, 0666)` (`vfs/file.go:107`). It opens `-shm` with mode `0666` too (`vfs/shm_ofd.go:34`, `vfs/shm_bsd.go:100`). Only the umask limits the mode. It copies a mode only when the URI parameter `modeof` is set (`vfs/file.go`, `osSetMode`). So with a umask of 022, a new `-wal` or `-shm` file gets mode 0644. Other users can then read the database pages in the `-wal` file.

What a port must keep:

1. Each check of `filemode.go`, `prepareDatabaseFile` and `inspectFiles` stays, with its defense-in-depth comment. No check is removed because the new driver makes files differently.
2. A new database file, `-wal` file and `-shm` file has mode 0600, whatever the umask of the process. A test proves it with umask 022.
3. An existing file with a wider mode still fails, or warns under `WithAllowWideFileMode`, as today.
4. Each layer has its own hostile test (`CLAUDE.md`, "Security code").

There are three possible ways to get 0600. The first is the `modeof` URI parameter. The second: the store makes the `-wal` and `-shm` files with 0600 before the first access. The third is a VFS wrapper. Nobody has tested which way covers `-shm`. The design of the port must choose one and test it.

### Strict bind (1 test)

"`TestRevocationConformance`: `column index out of range` when a revocation replay binds more arguments than the statement has. modernc accepts this; it may be a real defect that the stricter driver finds."

A statement that gets more arguments than it has parameters is probably a defect in our code, whatever the driver. The modernc driver does not report it. So this is a bug report now, separate from this RFC. A port must not make the bind less strict to pass the test. It must fix the call.

## Options

### A. Keep modernc (do nothing)

- Cost: the contention stays. The restore suite stays at 178 s on disk in the benchmark. CI keeps the `checkptr` exception for `modernc.org/...`. A server with many concurrent readers keeps one allocation lock for all connections. Nobody has measured that production cost.
- Gain: no new dependency, no port, no risk to the file mode checks. The store and the tests stay as they are.

### B. Switch to ncruces in all packages

- Cost: three new modules (see "The new modules"). The owner approved them on 2026-12-05. A port of the 3 failure classes, with the file mode work as security code. A review of a large generated file (4.7 MB of Go) that we do not maintain. It replaces another file that we do not maintain. Memory for each connection may be higher. The SQLite version and the update rhythm follow a different maintainer.
- Gain: the measured cuts in test time, and 1661 s to 91 s of contention in the restore suite. One SQLite engine in the module. The `checkptr` exception for `modernc.org/...` may go away. Whether the translated ncruces code needs its own exception is not measured.
- It keeps ADR 3: the driver has no cgo.

### C. A build-time choice of the driver

A build tag or a registered driver name selects modernc or ncruces.

- Cost: both engines stay in go.mod. Each driver needs its own error codes in `translate` and in the three `is...Violation` functions, so the `Classifier` has two forms. The file mode checks must pass with both. Each CI run must test both, or one form goes untested. Two release binaries, or one choice that most users never see. This also adds a setting with no user need. "No magic" in `CLAUDE.md` asks for plain, explicit code.
- Gain: a fallback if ncruces has a defect in production. The same fallback is available with a revert of option B, because no tag has shipped yet.

## Recommendation

Option B, in this order. Each step is one pull request.

1. File the strict bind defect as a bug issue, and fix it on modernc first. It is a defect in any case.
2. Measure on Linux, on the CI runner, with and without `-race`. Measure the whole package of `internal/store/sqlite`, and the memory of a store with its read pool. Add the numbers to this RFC.
3. Port the store (the dependency is approved). Keep each file mode check, and add a test with umask 022. Keep the busy limit and `translate`. Do not import the `embed` package.
4. In a separate pull request, change the other packages that register or name the driver, and remove the modernc modules with `go mod tidy`. Remove the `checkptr` exception only if a measurement supports it.

Option C costs more than a revert of B and gives the same fallback. No tag has shipped, so a revert needs no upgrade path (ADR 72).

## ADR check

- ADR 3, `docs/adr/0003-sql-persistence-per-dialect.md` lines 22 and 23: "PostgreSQL uses pgx directly. SQLite uses a pure-Go driver so binaries need no cgo." ncruces v0.38.0 has no cgo. Options A, B and C keep this decision. ADR 3 is not owner-tagged. ADR 274 supersedes two other decisions of ADR 3, not this one.
- ADR 3, lines 28 and 29: "Duplicate inserts use `ON CONFLICT DO NOTHING` and inspect affected rows, so adapters never parse driver-specific error codes." ADR 274 supersedes this line (see below). Option B keeps the `ON CONFLICT DO NOTHING` form.
- ADR 274, `docs/adr/0274-dialect-neutral-store-logic.md` lines 55 to 60, decision 8: "Only the `Classifier` of a dialect parses driver error codes. No driver error or code leaves the dialect package. One function, `sqlstore.Write`, checks the installation state and the fence in the transaction of each write. `ON CONFLICT DO NOTHING` with a check of the affected rows stays the first choice for a duplicate insert." Option B changes the codes inside the SQLite dialect only. Option C needs two code sets in one dialect.
- ADR 274, line 102: "Only the `Classifier` of a dialect parses driver error codes, and no driver error leaves the dialect package." Same as above.
- ADR 274, lines 35 to 37, decision 3 (owner): "SQLite has one write connection and a read pool. A Go semaphore admits the one writer. The wait has a limit. When the limit passes, the write fails closed with an error. It does not wait without end." The busy rules of a port must keep "The wait has a limit".
- `CLAUDE.md`, "Working in this repo": "Ask before adding a dependency." Dependency approved (owner, 2026-12-05).
- ADR 7, `docs/adr/0007-strict-linting-as-a-gate.md` lines 27 and 28: "Dependencies are pinned exactly, and new versions are adopted only once they are at least two weeks old." Draft PR #4722 pins v0.38.0 for this reason. `scripts/module-age-gate.py` checks it (`MIN_AGE_DAYS = 14`).
- ADR 250 (defense in depth): the file mode checks are security code. Option B keeps each check and its comment.
- ADR 278 (Linux and macOS): the ncruces VFS has separate lock code for Linux (`shm_ofd.go`) and for BSD and macOS (`shm_bsd.go`). The port must pass on both platforms in CI.
- ADR 72: no tag has shipped a SQLite database, so a driver change needs no upgrade code. The file format of SQLite does not change.
- ADR 42 and ADR 362 decision 5: backups stay portable. A driver change does not change the backup format.

No owner-tagged ADR blocks option B.

## Open questions

Open questions: none. The owner accepts or changes the decision on the pull request of this RFC.

## Checklist

- [x] Tolerates asynchronous replication between installations: each namespace writes only its own half, under its own fence, and no write waits for another installation (ADR 248 decisions 3, 6 and 9). The driver is local to one process and one database file. It changes no write path, no fence and no data shape.

## Outcome

Accepted by the owner on 6 December 2026 as [ADR 415](../adr/0415-the-sqlite-store-uses-the-ncruces-driver.md). The SQLite store uses `github.com/ncruces/go-sqlite3` (option B), in the order of the recommendation.

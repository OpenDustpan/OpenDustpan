## 0. Confirm against the code

- [ ] 0.1 Confirm that no metric reads `name_locks`: `rg -n "dustpan_name_locks|CountNameLocks|NameLockRowCounter" .` lists nothing. Check: the output is empty.
- [ ] 0.2 Confirm the prune of #3605 is on main: `rg -n "NamePruneMaxRun" internal/authgate/namelock.go` lists the constant. Check: one match.

## 1. Failing tests first

Each test fails on main because the symbol or the family is missing.

- [ ] 1.1 `internal/authgate/authgatetest/namelocks.go`: cases `counts every row of every scope` and `count follows the prune`. The suite asserts the port on the harness store with `storeAs`-style check. Check: the cases fail to compile on main, and pass on SQLite and PostgreSQL after task 2.
- [ ] 1.2 `internal/metrics/namelocks_test.go`: `TestNameLockRowsGauge` (scenario Count of the rows), `TestNameLockRowsReadsOncePerTTL` (One read for two scrapes), `TestNameLockRowsReadError` (Failed read). Check: each fails on main.
- [ ] 1.3 `pkg/dustpan/namelock_metrics_test.go`: `TestNameLockGaugeScrape` with rows `three counts`, `store without the port` (as `noPurgeCountReader` in `blobpurge_metrics_test.go`) and `no token`. Check: each fails on main.
- [ ] 1.4 `e2e/both_test.go`: after one failed sign-in, the scrape of `/api/server/metrics` holds `dustpan_name_locks` with a value of 1 or more. Check: the step fails on main.
- [ ] 1.5 `docs/guides/observe.md` check: `make docs-lint` passes with the new section (scenario The guide lists the families).

## 2. Build

- [ ] 2.1 `internal/authgate/namelock.go`: add `NameLockRowCounter`.
- [ ] 2.2 `internal/store/postgres/queries.sql` and `internal/store/sqlite/queries.sql`: add `CountNameLocks :one`. Run `make generate`. Check: `sqlc diff` is clean.
- [ ] 2.3 `internal/store/postgres/namelocks.go`, `internal/store/sqlite/namelocks.go`: add `CountNameLockRows`. SQLite takes `s.mu.RLock()` as `CountBlobPurges` does.
- [ ] 2.4 `internal/store/storefault/storefault.go`: forward the method after `s.before`.
- [ ] 2.5 `internal/metrics/namelocks.go`: add `RegisterNameLockRows`.
- [ ] 2.6 `pkg/dustpan/namelock_metrics.go` and the call in `pkg/dustpan/dustpan.go` `prepareBackground`.

## 3. Docs

- [ ] 3.1 `docs/guides/observe.md`: two rows in the family table, a paragraph and the alert rules. Write in simplified technical English.
- [ ] 3.2 `docs/guides/local-users.md`: one sentence in the section of the prune that links to the new paragraph.

## 4. Definition of done

- [ ] 4.1 `make test-changed` passes. Check: the command exits 0.
- [ ] 4.2 `make check` reports zero findings. Check: the command exits 0.

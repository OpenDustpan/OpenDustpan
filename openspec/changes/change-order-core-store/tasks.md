SECURITY: this change is security code (ADR 250). The store is the last layer that keeps a change order in its namespace. Each layer has its own hostile table, and each guard has a removal test. Review: a cheap-model review of the change, a Claude review for security (rev2), and the Opus review of the stack.

## 0. Confirm against the code first

- [ ] 0.1 Read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 SECURITY. Write the NEW suite `pkg/changeorder/changeordertest` with the NEW `changeordertest.RunStore` and the NEW `changeordertest.Harness`. Cases: a create and a get; a list with each filter and two pages; a page size of 101; a page token that the store did not make; a zero fence; a create with the fence of another namespace; a close with the fence of another namespace; a stale fence (`namespace.ErrFenced`); an audit entry of another namespace; 1,001 open orders in one namespace and 17 for one unit; a stale version; a close by a principal that is not an author; a close with no reason; a close on a terminal order; an expiry before and after 30 days; a damaged row; and no change after each error. Each case expects the sentinel that the design names. Check: NEW test `TestRunStoreReference` in the NEW file `pkg/changeorder/memstore_test.go` fails on main (the package does not exist).
- [ ] 1.2 SECURITY. Add the NEW files `internal/store/sqlite/changeorders_test.go` and `internal/store/postgres/changeorders_test.go`, each with NEW `TestChangeOrderConformance` that runs `changeordertest.RunStore`, NEW `TestChangeOrderSchemaHostile` and NEW `TestChangeOrderBackupRoundTrip`. Add a case with two creates at the same time to the PostgreSQL file. Check: NEW test `TestChangeOrderConformance` in `internal/store/sqlite` fails on main.

## 2. Build

- [ ] 2.1 SECURITY. Add the NEW file `pkg/changeorder/store.go` with the NEW port `changeorder.Store`, `changeorder.Filter` and `changeorder.Page`, and the reference adapter in memory in `pkg/changeorder/memstore_test.go`. Check: `TestRunStoreReference` passes each case with no skipped case, and removing the zero fence check of the reference adapter makes one case fail.
- [ ] 2.2 SECURITY. Add the tables `change_orders` and `change_order_units` with their checks and indexes to `internal/store/sqlite/migrations/0168_baseline.sql` and `internal/store/postgres/migrations/0168_baseline.sql`, in the name order of each baseline. Add the queries to `internal/store/sqlite/queries.sql` and `internal/store/postgres/queries.sql`, and run `make generate`, which writes `internal/store/sqlite/internal/db` and `internal/store/postgres/internal/db`. Check: `sqlc diff` is clean, and `TestChangeOrderSchemaHostile` passes in `internal/store/sqlite`.
- [ ] 2.3 SECURITY. Add the NEW files `internal/store/sqlite/changeorders.go` and `internal/store/postgres/changeorders.go`. Each write checks the fence, the audit entries and the limits in its transaction, and each read calls the NEW `changeorder.Restore` of `change-order-core`. Check: `TestChangeOrderConformance` passes in `internal/store/sqlite` and `internal/store/postgres`, and removing the fence check or the limit count makes one case fail.
- [ ] 2.4 Add both tables to the backup of the namespace: `pkg/backup/backup.go`, the NEW file `pkg/backup/portable_change_orders.go`, `pkg/backup/portable_tables.go`, the NEW files `internal/store/sqlite/backup_change_orders.go` and `internal/store/postgres/backup_change_orders.go`, `internal/store/sqlite/backup_columns.go` and `internal/store/postgres/backup.go`. Check: `TestChangeOrderBackupRoundTrip` passes in both adapters, and `go test ./pkg/backup/...` passes.

## 3. Definition of done

- [ ] 3.1 No route: the test calls `changeordertest.RunStore` against the reference adapter and both SQL adapters only. Check: `go test -race -timeout 60m ./pkg/changeorder/... ./internal/store/sqlite/... ./pkg/backup/...` passes.
- [ ] 3.2 Agent pre-run (human run-through in person-steps (change-order-core-store 3.2)): Usability check: a reader of `go doc ./pkg/changeorder Store` finds each error of each method. Check: the pull request body holds the `go doc` output.
- [ ] 3.3 Full check. Check: `make check` reports zero findings, with the PostgreSQL suite. Confirmed by: CI (the agent runs the fast checks only).

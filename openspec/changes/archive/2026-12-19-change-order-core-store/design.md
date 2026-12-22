## Context

`change-order-core` gives the domain values of change orders. This change adds the NEW port `changeorder.Store`, the NEW suite `changeordertest.RunStore` and the two SQL adapters. The store is security code (ADR 250): it is the last layer that keeps a change order in its namespace. A wrong fence check lets a principal of one namespace close a change order of another namespace, or learn that it exists.

## Decisions

1. **Five methods of the port.** The NEW `changeorder.Store` has `Create`, `Get`, `List`, `Close` and `Expire`, with the signatures of ADR 196 decision 2. The later changes add the other methods with their suite cases.
2. **Fences.** Each write takes a `namespace.Fence` and checks it in its transaction. A zero fence gives the NEW sentinel `changeorder.ErrInvalid`. A create with the fence of another namespace gives the NEW sentinel `changeorder.ErrInvalid`. A create checks in its transaction that each unit ID is a row of the `inventory` table of the namespace of the fence. The transaction reads the namespace row by the fence name, in the same transaction that checks the failover version, and uses the id of that row. It never uses a namespace name from the request or from the unit reference. A unit ID of another namespace, or an unknown one, gives the NEW sentinel `changeorder.ErrInvalid` and stores nothing, also when the unit reference names the namespace of the order. A deleted unit answers as an unknown unit ID: a unit with a row in the `inventory_deleted` table, or with no row in the `inventory` table, gives the NEW sentinel `changeorder.ErrInvalid` with the message of an unknown unit ID, also when an `inventory` row of it is still present. This is like `internal/api/drift/drift.go` (line 168, errNotFound), which answers a purged unit as unknown, and like `internal/api/drift/target.go` (resolveUnit), where a deleted unit and a purged unit answer alike. A write on a stored order with the fence of another namespace gives the NEW sentinel `changeorder.ErrNotFound`. A stale fence gives `namespace.ErrFenced`. An error changes nothing.
3. **Audit entries in the transaction.** Each write takes its audit entries and appends them in its transaction. An entry that names another namespace gives the NEW sentinel `changeorder.ErrInvalid` and changes nothing. The service of `change-order-core-api` builds the entries.
4. **The domain value decides.** `Close` reads the stored order, calls the NEW `changeorder.Order.Close` of `change-order-core` and writes the result. `Expire` calls the NEW `changeorder.Order.Expire` of `change-order-core` the same way. The adapter never sets a state itself.
5. **Optimistic version.** `Close` takes the version that the caller read. A stored version that differs gives the NEW sentinel `changeorder.ErrConflict`. Each write adds 1 to the version.
6. **Limits in the transaction.** `Create` counts the open change orders of the namespace and of each unit in its transaction. Above 1,000 for the namespace or 16 for one unit, it gives the NEW sentinel `changeorder.ErrLimit` and stores nothing. PostgreSQL locks the row of the namespace for update first, so two creates at the same time cannot both pass the count.
7. **Rows rebuilt through the domain.** Each read calls `changeorder.Restore`. A row that fails the checks gives the NEW sentinel `changeorder.ErrInvalid`, and the store serves no part of it.
8. **List.** The NEW `changeorder.Filter` has a namespace, states, a stable unit ID, a stable author principal ID, a page size of 1 to 100 (50 when zero) and an opaque page token. The order is the creation time, then the ID. A bad state value, a page size above 100 or a page token that the store did not make gives the NEW sentinel `changeorder.ErrInvalid`. The page token holds the namespace of the filter, the time and the ID of the last row, and the store checks it before use. A token of namespace A used on a filter of namespace B gives the NEW sentinel `changeorder.ErrInvalid`. The list in the store does not check access. The service of `change-order-core-api` filters by `changeorder:read` (ADR 197 decision 4).
9. **Tables.** `change_orders` holds one row for each change order: `id`, `namespace_id`, `title`, `description`, `creator_id`, `creator_subject`, `state`, `version`, `revision`, `closed_by_id`, `closed_by_subject`, `close_reason`, `closed_at_ms`, `created_at_ms` and `updated_at_ms`. `change_order_units` holds one row for each unit of a revision: `change_order_id`, `revision`, `unit_id`, `tool` and `name`. The schema checks the nine state values, the title length, the description length and a non-empty reason when `closed_at_ms` is set. Timestamps are Unix milliseconds. `namespace_id` is the stable ID of the namespace, with the foreign key `REFERENCES namespaces (id)`, like the `object_context` table of the baseline. A read gets the namespace name with a join on `namespaces`.
10. **Backup.** Both tables are data tables of the namespace. The backup lists them in `backup.Tables`, in the portable description, and in the backup columns of each dialect. `namespace_id` is a namespace ID column of the backup, as for `object_context`, so a restore writes the ID of the namespace of the restore.
11. **A namespace made again.** The stable namespace ID keys each row, never the name (ADR 362). A namespace made again under the same name gets a new ID, so it never sees the change orders of the old namespace. Main has no purge of a namespace. The foreign key refuses the delete of a namespace row that change orders still reference, so a later purge must delete the change orders first, in its transaction.
12. **Close and expiry at the same time.** `Close` and `Expire` each check the version in the update, in the same transaction as the audit entry. `Expire` checks the version that its own transaction read. It never checks a version that a read outside that transaction gave, for example the version of the list that found the idle change order. Of a close and an expiry at the same time, one ends the change order. The other gives the NEW `changeorder.ErrConflict` or the NEW `changeorder.ErrFinished` of `change-order-core` and writes no audit entry.

## Updates from the build

Each item follows a current rule or the code on main, so no item is an open question.

- **Location.** The package of `change-order-core` lands in `internal/changeorder` (ADR 272 decision 4). This change adds the port to `dustpan.UnitStorePorts` and moves the package to `pkg/changeorder` in the same pull request, as ADR 272 says: "A package returns to `pkg/` in the pull request that makes `NewServer` take its port."
- **One value for the fence and the entries.** `changeorder.Fenced` holds the fence and the audit entries of one write, so `CloseChangeOrder(ctx, id, c, version, w)` has five arguments, the most that the `argument-limit` rule of `.golangci.yml` allows.
- **Method names.** One SQL `Store` type serves each port, so a method `Get` or `Close` collides with the methods of other ports (`Close` closes the database). The port methods are `CreateChangeOrder`, `GetChangeOrder`, `ListChangeOrders`, `CloseChangeOrder` and `ExpireChangeOrder`, like `PutLock` of the manual locks.
- **Suite signature.** `make sdk-surface` refuses an exported SDK type that the port closure does not reach, and CI refuses a new line in the SDK baseline. So the suite exports only `changeordertest.RunStore(t *testing.T, newStore func(t *testing.T) changeorder.Store)`. The store that `newStore` returns must also have the helper methods of the suite: `MakeNamespace`, `BumpFence`, `AddUnit`, `DeleteUnit`, `RemakeNamespace`, `DamageTitle` and `AuditEntries`. The suite reads them through an unexported interface.
- **Reachable values.** For the same check, each exported type of `pkg/changeorder` is reached from the port: the NEW methods `changeorder.State.Next`, `changeorder.Actor.CheckAgent`, `changeorder.Order.Record` and `changeorder.Filter.Cursor`, and `changeorder.Record` embeds `changeorder.Input`.
- **Shared rules.** The NEW package `internal/store/changeorderstore` holds the rules that both SQL adapters share, behind a `Tx` of one transaction, like `internal/store/driftstore`. The NEW `changeorder.CheckWrite` checks the fence and the audit entries before a transaction in each adapter. A write with no audit entry gives `changeorder.ErrInvalid`.
- **Page tokens.** The token holds the namespace ID, the time and the ID of the last row. A token that does not parse as a token of the store, or that names another namespace, gives `changeorder.ErrInvalid`. The token is not signed: it moves a list of a namespace that the caller can already list, and the service filters each page by access.
- **PostgreSQL lock.** The fence check holds the namespace row `FOR SHARE`, so a row lock `FOR UPDATE` deadlocks two creates. A create takes the NEW transaction lock `LockChangeOrderCreates` (`pg_advisory_xact_lock`, like `LockNamespaceCreatesExclusive`) before it counts.
- **Columns.** `change_orders` also holds `creator_kind` and `closed_by_kind`, so `changeorder.Restore` checks the kind of a stored actor, and `change_order_units` holds `position`, the order of the units of the revision.
- **Damaged row.** The schema refuses a title of 201 characters, so the suite damages a row with a title that holds a newline, which the schema takes and `changeorder.Restore` refuses.
- **Test files.** The SQL tests need SQL past the adapter (the inventory rows, the damaged row, a namespace made again), so they are the internal tests `internal/store/sqlite/changeorders_internal_test.go` and `internal/store/postgres/changeorders_internal_test.go`.
- **Backup.** `TestChangeOrderBackupRoundTrip` takes a portable backup, restores it with `ApplyStaging` and reads the same change order, and a damaged row fails the stage with `backup.ErrCorrupt` (NEW `checkStagedChangeOrders` in each dialect). The case of a namespace made again under the same name is the conformance case `a namespace made again lists no old change order`. `pkg/backup/devstrip_coverage_test.go` keeps the creator and closer columns as records that grant no action.

## Contract

- NEW `changeorder.Store` (in the NEW file `pkg/changeorder/store.go`):

  ```go
  type Store interface {
      // Create stores o in planning with revision 1. ErrInvalid for a bad
      // field, a unit of another namespace, a zero fence, a fence of
      // another namespace or an audit entry of another namespace.
      // ErrLimit. namespace.ErrFenced.
      Create(ctx context.Context, o Order, f namespace.Fence, e []audit.Entry) (Order, error)
      // Get reads one change order. ErrNotFound.
      Get(ctx context.Context, id ID) (Order, error)
      // List reads one page. ErrInvalid for a bad filter or cursor.
      List(ctx context.Context, q Filter) (Page, error)
      // Close ends the change order closed. ErrNotFound, ErrReasonRequired,
      // ErrNotAuthor, ErrApplying, ErrAgentDenied, ErrFinished,
      // ErrConflict. namespace.ErrFenced.
      Close(ctx context.Context, id ID, c Closure, version int64, f namespace.Fence, e []audit.Entry) (Order, error)
      // Expire ends an idle change order. ErrTransition when it saw a
      // write after now minus DefaultIdleTimeout, or when it is applying.
      // ErrNotFound, ErrFinished. namespace.ErrFenced.
      Expire(ctx context.Context, id ID, now time.Time, f namespace.Fence, e []audit.Entry) (Order, error)
  }
  ```

- NEW `changeorder.Filter` with the fields `Namespace`, `States`, `Unit`, `Author`, `PageSize` and `PageToken`, and NEW `changeorder.Page` with the fields `Orders` and `NextPageToken`.
- NEW `changeordertest.RunStore(t *testing.T, h Harness)`. The NEW `changeordertest.Harness` gives a new empty store, a fence of a namespace, a stale fence of the same namespace, a fence of another namespace, a way to add a unit to the inventory of a namespace, a way to mark a unit deleted while its `inventory` row stays, a way to make a namespace again under the same name, and a way to write a damaged row.
- NEW tables `change_orders` and `change_order_units` in each baseline. NEW indexes on `(namespace, state)` and on `unit_id`.

## Structure

- The domain value decides each state, and the adapter only stores it. So the SQLite and the PostgreSQL adapters cannot differ on a transition.
- One suite runs against the reference adapter and both SQL adapters, so a case that passes in memory and fails in SQL is visible in CI.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Store port (`changeordertest.RunStore`) | Zero fence; fence of another namespace; stale fence; audit entry of another namespace; unit ID of another namespace; limits; version; damaged row; bad filter and page token; page token of another namespace; stable namespace ID. | NEW cases in `changeordertest.RunStore`, run by NEW `TestRunStoreReference`, NEW `TestChangeOrderConformance` in `internal/store/sqlite/changeorders_test.go` and NEW `TestChangeOrderConformance` in `internal/store/postgres/changeorders_test.go`. Each error case also checks that the order and the audit log did not change. |
| Schema | State values, lengths, reason of a closure. | NEW `TestChangeOrderSchemaHostile` in each adapter: a direct insert with an unknown state, a title of 201 characters and a closure with no reason. Each one fails. |
| Backup | Both tables in the backup of the namespace; the namespace ID column. | NEW `TestChangeOrderBackupRoundTrip` in each adapter takes a backup of a namespace, restores it and reads the same change order. A second case restores into a namespace made again under the same name, and a change order of the old namespace that is not in the backup is not visible. The coverage check of each dialect fails while a column is missing. |
| Concurrent writes (PostgreSQL) | The version check of `Close` and `Expire`. | NEW case in `internal/store/postgres/changeorders_test.go`: a close and an expiry at the same time give one terminal state and one audit entry. |

Each guard has a removal test: remove the guard and its hostile test fails. The pull request body lists the guard and the test of each pair.

## Risks

- PostgreSQL and SQLite count the limits in different ways. The suite case with 1,001 open orders and 17 open orders for one unit runs on both. A NEW case with two creates at the same time runs on PostgreSQL, and a NEW case with a close and an expiry at the same time.
- The tables grow in later changes. Each later change edits the baselines in place, as (read only) `internal/store/AGENTS.md` says.

## Context

`change-order-core` gives the domain values of change orders. This change adds the NEW port `changeorder.Store`, the NEW suite `changeordertest.RunStore` and the two SQL adapters. The store is security code (ADR 250): it is the last layer that keeps a change order in its namespace. A wrong fence check lets a principal of one namespace close a change order of another namespace, or learn that it exists.

## Decisions

1. **Five methods of the port.** The NEW `changeorder.Store` has `Create`, `Get`, `List`, `Close` and `Expire`, with the signatures of ADR 196 decision 2. The later changes add the other methods with their suite cases.
2. **Fences.** Each write takes a `namespace.Fence` and checks it in its transaction. A zero fence gives the NEW sentinel `changeorder.ErrInvalid`. A create with the fence of another namespace gives the NEW sentinel `changeorder.ErrInvalid`. A write on a stored order with the fence of another namespace gives the NEW sentinel `changeorder.ErrNotFound`. A stale fence gives `namespace.ErrFenced`. An error changes nothing.
3. **Audit entries in the transaction.** Each write takes its audit entries and appends them in its transaction. An entry that names another namespace gives the NEW sentinel `changeorder.ErrInvalid` and changes nothing. The service of `change-order-core-api` builds the entries.
4. **The domain value decides.** `Close` reads the stored order, calls the NEW `changeorder.Order.Close` of `change-order-core` and writes the result. `Expire` calls the NEW `changeorder.Order.Expire` of `change-order-core` the same way. The adapter never sets a state itself.
5. **Optimistic version.** `Close` takes the version that the caller read. A stored version that differs gives the NEW sentinel `changeorder.ErrConflict`. Each write adds 1 to the version.
6. **Limits in the transaction.** `Create` counts the open change orders of the namespace and of each unit in its transaction. Above 1,000 for the namespace or 16 for one unit, it gives the NEW sentinel `changeorder.ErrLimit` and stores nothing. PostgreSQL locks the row of the namespace for update first, so two creates at the same time cannot both pass the count.
7. **Rows rebuilt through the domain.** Each read calls `changeorder.Restore`. A row that fails the checks gives the NEW sentinel `changeorder.ErrInvalid`, and the store serves no part of it.
8. **List.** The NEW `changeorder.Filter` has a namespace, states, a stable unit ID, a stable author principal ID, a page size of 1 to 100 (50 when zero) and an opaque page token. The order is the creation time, then the ID. A bad state value, a page size above 100 or a page token that the store did not make gives the NEW sentinel `changeorder.ErrInvalid`. The page token holds the time and the ID of the last row, and the store checks it before use. The list in the store does not check access. The service of `change-order-core-api` filters by `changeorder:read` (ADR 197 decision 4).
9. **Tables.** `change_orders` holds one row for each change order: `id`, `namespace`, `title`, `description`, `creator_id`, `creator_subject`, `state`, `version`, `revision`, `closed_by_id`, `closed_by_subject`, `close_reason`, `closed_at_ms`, `created_at_ms` and `updated_at_ms`. `change_order_units` holds one row for each unit of a revision: `change_order_id`, `revision`, `unit_id`, `tool` and `name`. The schema checks the nine state values, the title length, the description length and a non-empty reason when `closed_at_ms` is set. Timestamps are Unix milliseconds.
10. **Backup.** Both tables are data tables of the namespace. The backup lists them in `backup.Tables`, in the portable description, and in the backup columns of each dialect.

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
- NEW `changeordertest.RunStore(t *testing.T, h Harness)`. The NEW `changeordertest.Harness` gives a new empty store, a fence of a namespace, a stale fence of the same namespace, a fence of another namespace, and a way to write a damaged row.
- NEW tables `change_orders` and `change_order_units` in each baseline. NEW indexes on `(namespace, state)` and on `unit_id`.

## Structure

- The domain value decides each state, and the adapter only stores it. So the SQLite and the PostgreSQL adapters cannot differ on a transition.
- One suite runs against the reference adapter and both SQL adapters, so a case that passes in memory and fails in SQL is visible in CI.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| Store port (`changeordertest.RunStore`) | Zero fence; fence of another namespace; stale fence; audit entry of another namespace; limits; version; damaged row; bad filter and page token. | NEW cases in `changeordertest.RunStore`, run by NEW `TestRunStoreReference`, NEW `TestChangeOrderConformance` in `internal/store/sqlite/changeorders_test.go` and NEW `TestChangeOrderConformance` in `internal/store/postgres/changeorders_test.go`. Each error case also checks that the order and the audit log did not change. |
| Schema | State values, lengths, reason of a closure. | NEW `TestChangeOrderSchemaHostile` in each adapter: a direct insert with an unknown state, a title of 201 characters and a closure with no reason. Each one fails. |
| Backup | Both tables in the backup of the namespace. | NEW `TestChangeOrderBackupRoundTrip` in each adapter takes a backup of a namespace, restores it and reads the same change order. The coverage check of each dialect fails while a column is missing. |

Each guard has a removal test: remove the guard and its hostile test fails. The pull request body lists the guard and the test of each pair.

## Risks

- PostgreSQL and SQLite count the limits in different ways. The suite case with 1,001 open orders and 17 open orders for one unit runs on both. A NEW case with two creates at the same time runs on PostgreSQL.
- The tables grow in later changes. Each later change edits the baselines in place, as (read only) `internal/store/AGENTS.md` says.

Issue: #4100.

Roadmap: the change order core of ADR 190, the second of three changes. Decisions: ADR 190 decisions 12 and 13; ADR 196 decisions 2, 6 and 11.

## Why

**Persona: platform engineer who runs OpenDustpan, and the developer who builds on the core.** A change order must survive a restart, move with the backup of its namespace and stay in its namespace. The values of `change-order-core` live in memory only. This change stores them in SQLite and PostgreSQL, behind one port with one conformance suite.

The user path this change must make work:

1. **Library.** The service calls the NEW `changeorder.Store.Create` with an order, the fence of its namespace and the audit entries. The store checks the fence and the limits, and writes the order and the entries in one transaction.
2. **Library.** The service calls the NEW `changeorder.Store.Get` and the NEW `changeorder.Store.List`. A list filters by state, unit and author, and gives pages of at most 100.
3. **Library.** The service calls the NEW `changeorder.Store.Close` and the NEW `changeorder.Store.Expire`. Each one applies the value change of `change-order-core` in its transaction.
4. **Backup.** The platform engineer takes a backup of a namespace. The backup holds the change orders of that namespace, and a restore brings them back.

Errors the person may hit: none in this change. The store returns the sentinels of `change-order-core`. The NEW change `change-order-core-api` maps them to HTTP answers.

Evidence for the claims above:

- No change order table exists on main. Proof: `rg -n 'change_orders' internal/store` gives no line.
- The values of `change-order-core` have no port. Proof: the design of `change-order-core` says "No port, no table and no route in this change."

## What Changes

The design section "Updates from the build" records the names and the shapes that the build changed: the move of the package from `internal/changeorder` to `pkg/changeorder` (ADR 272 decision 4), the port method names `CreateChangeOrder`, `GetChangeOrder`, `ListChangeOrders`, `CloseChangeOrder` and `ExpireChangeOrder`, the NEW `changeorder.Fenced` (the fence and the audit entries of one write, because `argument-limit` allows five arguments), the suite signature, the shared package `internal/store/changeorderstore` and the internal test files.

- NEW file `pkg/changeorder/store.go` with the NEW port `changeorder.Store` (`Create`, `Get`, `List`, `Close`, `Expire`) and the NEW types `changeorder.Filter` and `changeorder.Page`.
- NEW package `pkg/changeorder/changeordertest` with the NEW `changeordertest.RunStore` and the NEW `changeordertest.Harness`, and a NEW reference adapter in memory in the NEW file `pkg/changeorder/memstore_test.go`.
- NEW tables `change_orders` and `change_order_units` in `internal/store/sqlite/migrations/0168_baseline.sql` and `internal/store/postgres/migrations/0168_baseline.sql`, in the name order of each baseline.
- NEW queries in `internal/store/sqlite/queries.sql` and `internal/store/postgres/queries.sql`, generated with `make generate`.
- NEW adapter files `internal/store/sqlite/changeorders.go` and `internal/store/postgres/changeorders.go`. Each adapter runs `RunStore` in the NEW files `internal/store/sqlite/changeorders_test.go` and `internal/store/postgres/changeorders_test.go`.
- The backup of a namespace holds the two NEW tables: `pkg/backup/backup.go`, the NEW file `pkg/backup/portable_change_orders.go`, `pkg/backup/portable_tables.go`, the NEW files `internal/store/sqlite/backup_change_orders.go` and `internal/store/postgres/backup_change_orders.go`, `internal/store/sqlite/backup_columns.go` and `internal/store/postgres/backup.go`.

Out of scope:

- The service, the actions, the routes, the audit entries of each request and the expiry schedule. They come in the NEW change `change-order-core-api`.
- The other methods of the port of ADR 196 decision 2: the attach, the observation of jobs, the analysis, the requirements, the reviews, the threads, the apply and the drafts. Each one comes with the change that needs it.
- The start of the durable plan operation in the transaction of the create (ADR 196 decision 2). It comes in the NEW change `change-order-plans`. Until then, a change order stays `planning`.
- The table of drafts and its backup exception (ADR 198 decision 4). It comes with the drafts.

Depends on: `change-order-core`.

## Usability

Where the path still costs the person time or surprises them:

- A change order stays `planning` until `change-order-plans` lands. The docs page of `change-order-core-api` says so in one line.
- A list above the limit of 100 for each page refuses the request with `changeorder.ErrInvalid`. It never cuts the page without a cursor.

## What main already does

Each fact names its file, line and function on main. The change specifies only the difference.

- A store write checks the fence and appends the audit entry in one transaction. (`internal/store/sqlite/manual_locks.go:25 (Store.PutLock)`)
- The fenced transaction helper of the manual locks. (`internal/store/sqlite/manual_locks.go:68 (Store.inFencedLockTx)`)
- A conformance suite that each SQL adapter runs. (`pkg/manuallock/manuallocktest/suite.go:65 (Run)`)
- The SQLite adapter runs the suite. (`internal/store/sqlite/manual_locks_test.go:12 (TestManualLockConformance)`)
- The backup tables of SQLite. (`internal/store/sqlite/backup_columns.go:459 (sqliteLaterBackupTables)`)
- The backup tables of PostgreSQL. (`internal/store/postgres/backup.go:118 (pgCopyTables)`)
- The portable description of each backup table. (`pkg/backup/portable_tables.go:79 (portableSpec)`)

## ADR check

Each quote is copied from the file in `docs/adr/`. A decision is owner-tagged when its text carries "(owner)" or "(owner, ADR N)", or when the ADR records decisions of the project owner.

**ADR 190: Change orders: one reviewed change across many units** (owner-tagged: decisions marked (owner); ADRs 191 to 198 give the parts).

- Decisions that apply: 12 (changed), 13 (current).
- Changed by: ADR 222; ADR 225 changes decisions 6 and 7; ADR 299 changes decisions 4, 9, 10, 12 and 14; ADR 300 changes decision 10; ADR 344 changes decision 14; ADR 365 refines decision 10; ADR 401 extends decision 3 and changes decision 10. Chain to the end: ADR 222, ADR 225, ADR 299, ADR 300, ADR 344, ADR 365, ADR 401.
- Current rule: this ADR, with ADR 222, 225, 299, 300, 344, 365, 401.
- Quote: "A namespace has at most 1,000 change orders that are not terminal. A unit is in at most 16 of them."
- Quote: "The store checks the namespace fence and appends the audit entries in the transaction of each write."
- Quote: "The backup of a namespace holds its change orders"
- Effect: `Create` counts the open change orders in its transaction. Each write checks the fence and appends its entries in its transaction. The backup holds the two tables.
- Conflict: none.

**ADR 196: Change order ports, errors, fences and conformance suites** (not owner-tagged).

- Decisions that apply: 2 (current), 6 (current), 11 (current).
- Changed by: ADR 222 changes decisions 1 and 5; ADR 230 changes decisions 1 and 5. Chain to the end: ADR 222, ADR 230.
- Current rule: this ADR, with ADR 222, 230.
- Quote: "A change order is never in the server scope, so the store refuses a zero fence."
- Quote: "A write on a stored change order with such a fence fails with `ErrNotFound`"
- Quote: "The store also refuses a write whose audit entry names another namespace."
- Quote: "`pkg/changeorder/changeordertest.RunStore` gets a reference adapter in memory in the tests of the package, so each case runs before any SQL adapter."
- Effect: The port has five methods of decision 2 with their signatures. The suite holds the cases of these five methods, and the later changes add their own.
- Conflict: none. The create does not start the plan operation yet, and the NEW change `change-order-plans` adds that start in the transaction of `Create`.

**ADR 250: Defense in depth for security code** (owner-tagged (all decisions)).

- Decisions that apply: 1 (current).
- Changed by: -. Chain to the end: none.
- Current rule: this ADR.
- Quote: "Each layer must stop the attack alone, without help from the others."
- Effect: The adapter checks the fence, the namespace of each unit and each audit entry, and the limits, apart from the domain values and the service. The schema checks the state values and the lengths again.
- Conflict: none.

## Open questions

none

Questions considered and answered:

- Can the create ship without the start of the plan operation? Yes, as a stage of the stack. The change order stays `planning` and expires after 30 days. No tag ships before `change-order-plans`.
- Is the change order a data table or a control table? A data table. ADR 196 decision 6 says that the backup of the namespace holds it.
- Does the adapter trust the domain value? No. It runs the NEW `changeorder.Restore` of `change-order-core` on each row that it reads, so a damaged row is refused.

Drafted by the PM from ADR 190 and ADR 196.

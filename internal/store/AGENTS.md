# SQL store: instructions for AI coding agents

These rules add to the rules in the root `AGENTS.md`. They do not replace them.

## Queries

- Write SQL by hand for each dialect. Put fixed queries in
  `internal/store/<dialect>/queries.sql` and generate them with sqlc
  (`make generate`). Never edit `internal/db`.
- Put a new query block in its place in the name order of `queries.sql`,
  never at the end of the file: next to the queries of its area, in the name
  order of those queries. Do not sort the existing blocks.
- Write dynamic queries by hand in the adapter. Use placeholders only.
- Run hand-written SQL only through a statement: `statementOf(text).exec`,
  `.query` or `.queryRow` (`statement.go` of each dialect). A statement counts
  the placeholders of the text against the arguments of the call and refuses a
  call that does not match. `golangci-lint` refuses `Exec`, `Query` and
  `QueryRow` on `*sql.DB`, `*sql.Tx`, `*sql.Conn`, `pgx.Tx` and
  `*pgxpool.Pool` outside a test. Put a fixed query in `queries.sql` instead.
- The linter reads a call by the named type of its receiver. It cannot read a
  call on an anonymous interface, an anonymous struct or a type parameter: it
  matches nothing for them. `make semgrep` covers these forms with the rules
  `store-no-raw-sql-call` (an `Exec`, `Query` or `QueryRow` call on any
  receiver) and `store-no-anonymous-sql-type` (an anonymous interface with an
  SQL method, or a struct that embeds a database handle). Both rules skip
  `statement.go`, `unavailable.go`, `internal/db` and test files. In a store
  package, use a named interface.

## Lock order in PostgreSQL

A write takes the locks of a namespace in this order:

1. The advisory lock of the scope `@server`, when the write needs it.
2. The advisory lock that orders the audit entries of the namespace, when the write
   holds the namespace in the shared form and appends an entry (`inSharedAppendTx`).
3. The write queue of the namespace: the shared form before `FOR SHARE`, the exclusive
   form before `FOR UPDATE`.
4. The row of the namespace.
5. The other rows.

- Do not take a lock of this list after a lock with a higher number. These are the only
  exceptions:
  - Each write can hold the row of the installation `FOR SHARE` before the queue. The
    writes that change that row hold no queue.
  - A write that holds the lock of `@server` can hold a row that it inserted, and the
    rows of principals that such an insert locks through a foreign key
    (`FOR KEY SHARE`), before the queue. A write that holds the queue and waits for such
    a row holds the lock of `@server` too. Do not lock the row of a principal in another
    form before the queue: a token exchange holds the queue without the lock of
    `@server`, and then locks the principal `FOR SHARE`.
  - A write that makes a namespace holds the new row of that namespace, and can hold the
    row of the housekeeping principal. No other write holds the queue of the new
    namespace and waits for that row.
  - A revocation holds the row that it inserted into the journal. No write waits for
    that row.
- Take the exclusive form through `openTx` or `runServerAuditTx`. The transaction
  adapters `jobRunner.Write`, `selfServiceRunner.run` and `inServerAuditTxHandle` also
  make an `auditlock.Open` directly. `TestOpenHasFewMakers` checks this list.
  Do not change a shared lock into an exclusive one. `auditlock` refuses it.
- Keep a write that holds the shared form short. While an exclusive writer waits for it,
  each later write of the namespace waits too, and each one keeps its connection.
- A transaction that locks more than one namespace alone holds the lock of `@server`.
- Do not start a transaction of the store inside another one. The second one can wait
  behind a writer that waits for the first one, and PostgreSQL does not see that deadlock.
- A new statement that locks a row of the table `namespaces` fails
  `TestNamespaceRowLocksHaveTheQueue`. Take the queue before it, and add it to the list
  of the test.

## Schema

- Until the first tag, each dialect has one migration file, the baseline in
  `internal/store/<dialect>/migrations/` (ADR 322).
- To change the schema, edit the baseline of each dialect in place. Put a new
  object in its place in the name order of the baseline, not at the end, so
  that parallel changes edit different lines.
- Do not add a numbered migration. Do not write migration, upgrade, alias or
  data-conversion code for a shape that no tag shipped.
- The store records the SHA-256 of each migration and refuses a database of
  another version of the baseline with `ErrSchemaDiverged`. An edit of a
  comment changes the SHA-256 too. For dev, run `opendustpan dev reset`
  (ADR 324).
- Timestamps are Unix milliseconds in `BIGINT`.
- When you run a store package directly, pass `-timeout 60m`. One run takes
  more than the default 10 minutes.

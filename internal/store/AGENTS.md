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
  matches nothing for them. In a store package, never define such a type with
  an SQL method (`Exec`, `Query`, `QueryRow` and the like). Use a named
  interface, and a reviewer refuses the other forms.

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

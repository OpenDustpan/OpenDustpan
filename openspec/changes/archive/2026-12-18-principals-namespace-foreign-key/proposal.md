---
version: 8
---

Issue: #4803.

## Why

**Persona: operator.** An operator restores a backup, or edits a database by hand, and expects the store to refuse a broken link between rows. The column `principals.namespace` names a namespace, but it has no foreign key. A principal row can name a namespace that has no row. Each reader of that column must then handle the case itself.

The user path this change must make work:

1. **Store.** A principal of a namespace holds the stable ID of a namespace that exists. The database refuses any other value, on SQLite and on PostgreSQL. A rename of the namespace changes no principal row.
2. **Installation.** A principal of the installation has no namespace. The column `namespace_id` holds NULL, not an empty string.
3. **API and CLI.** No answer changes. The field `namespace` of a principal stays an empty string for a principal of the installation.
4. **Backup and restore.** A backup holds the column `namespace_id` of each principal. A restore that keeps a principal whose namespace ID the backup does not hold fails with the existing mismatch error, before the database refuses the row.
5. **Docs.** No user page changes. The behavior that a user sees does not change.

Errors the person may hit, and the one command that helps:

| Error | What the answer says | The command that helps |
| --- | --- | --- |
| A kept principal names a namespace that the staged backup does not hold. | The restore stops with `ErrRestoreAccessMismatch` and names the principal and the namespace. | `GET /api/server/principals/{id}` |

Evidence for the claims above:

- Both baselines hold the column without a foreign key. Proof: `rg -n "namespace" internal/store/sqlite/migrations/0168_baseline.sql` shows `namespace TEXT NOT NULL DEFAULT ''` in the table `principals`, and the PostgreSQL baseline shows `namespace text DEFAULT ''::text NOT NULL`.
- The column of the other tables that name a namespace has a foreign key to `namespaces (name)`. Proof: (read only) `internal/store/sqlite/migrations/0168_baseline.sql`, for example the table `placement_rules`.

## What Changes

- The column `principals.namespace` becomes `principals.namespace_id`, nullable, with a foreign key to `namespaces (id)`, in the baseline of each dialect and in the portable backup. NULL means a principal of the installation.
- The queries of both stores read the name of the namespace through the ID, write the ID of the namespace of a name, and compare the ID with a null-safe operator. A name with no namespace matches no row.
- The checks of a staged backup and of a restore read a NULL namespace ID as the installation, and the check of a kept principal compares IDs.
- A test of each dialect sends a hostile row straight to the database, and a conformance row shows that the namespace of a principal round-trips through the port.

## ADR check

No ADR changes. ADR 362 decision 1 (owner, 2026-11-08) applies: a namespace can be renamed, or purged and made again with the same name, so the stored reference is the namespace ID, not the name (see `design.md`). ADR 220 decision 1 lists the principals among the rows that hold a namespace ID. ADR 363 lets existing name columns wait for the namespace ID change; it does not ask a new reference to use the name. The rule "Until the first tag, each dialect has one baseline" (`internal/store/AGENTS.md`) lets this change edit the baselines in place.

## Open questions

none

Questions that were considered:

- Generated column or nullable column with a foreign key? The lead decided: nullable column with a foreign key. The decision is in `design.md`.
- The name or the ID of the namespace? The ID, by ADR 362 decision 1. The decision is in `design.md`.
- Does the foreign key need a numbered migration? No. No tag shipped the old shape, so the baselines change in place.
- Does the foreign key block the delete of a namespace that holds principals? Yes: the foreign key restricts, as each other foreign key to `namespaces`. No delete path of a namespace row exists in the server. The tests in the tasks show the result on each dialect.

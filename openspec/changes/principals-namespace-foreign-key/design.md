## Context

`principals.namespace` holds the name of the namespace of a principal, or an empty string for a principal of the installation. The empty string is not a namespace, so a foreign key cannot cover the column as it is.

## Decisions

1. **Nullable column with a foreign key.** The column is `namespace TEXT REFERENCES namespaces (name)`. NULL means a principal of the installation. The decision is from the lead of the project (option a of the issue). A generated column is not used. The issue stays open for no other option.
2. **The domain type does not change.** `principal.Principal.Namespace` stays a `namespace.Name`, and the empty name means the installation. The adapters translate: they write an empty name as NULL and read NULL as an empty name.
3. **Null-safe comparison.** Each query that compares the column uses `IS` (SQLite) or `IS NOT DISTINCT FROM` (PostgreSQL), so that the installation scope still matches itself.
4. **Defense in depth.** The foreign key is a database layer. The service check of the fence, the check of a kept principal in a restore and the check of the staged backup stay. Each layer has its own test.
5. **No upgrade path.** No tag shipped the old shape. The baselines change in place, and the stored hash of each baseline changes (`ErrSchemaDiverged` for an old development database; `opendustpan dev reset` clears it).

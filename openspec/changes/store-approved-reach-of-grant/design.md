## Context

The change check-reach-when-grant-membership checks cover inside the write transaction of a grant with a cover proof. This change stores the reach that the proof covered with the grant, so that later changes can compare the current reach of the target with it.

## Decisions

1. **The record.** The approved reach is a sorted set of action and object pairs of the target at the time of the grant, taken from the cover proof in the same transaction. It is written only inside the transaction of the grant that it derives from. A grant of a role with no delegation action stores the empty set. A grant that the server writes outside `Service.Grant` has no cover proof (the first administrator, the temporary site administrator, the demo users, the housekeeping grants `grt-housekeeping-*`). Its reach is computed from the role of the grant at the write, in the same transaction (owner, 2026-12-05). ADR 409 decision 8 applies this rule to the housekeeping grants too, at each write path.
2. **The column.** One text column `approved_reach` on the grants table, with the empty text as its default, in the baseline of each dialect. No new table.
3. **The export.** The access review export lists the approved reach of each grant as a sorted list of pairs.
4. **The store computes the reach of a server-made grant.** For the temporary site administrator (pkg/accesstoken/host.go) and the demo users (internal/localusersvc/demo.go), the store adapter computes the reach from the role in its write transaction. These are `CreateHostRecovery` in internal/store/sqlite/hostrecovery.go and internal/store/postgres/hostrecovery.go, and `CreateGrant` in internal/store/sqlite/access.go and internal/store/postgres/access.go. The service does not compute the reach. When the service gives a reach, the adapter compares it with the computed reach and refuses a difference with no row. The first administrator and the housekeeping grants are written in the store already, so the same rule applies there.

## Store and backup

The approved reach is a column of the grant, so each adapter and the backup carry it. The files internal/store/sqlite/migrations/0168_baseline.sql, internal/store/postgres/migrations/0168_baseline.sql, internal/store/sqlite/queries.sql, internal/store/postgres/queries.sql, internal/store/sqlite/access.go and internal/store/postgres/access.go write it in the transaction of the grant. pkg/backup/access_tables.go, pkg/backup/portable_tables.go, pkg/backup/devstrip_coverage_test.go, internal/store/sqlite/backup_columns.go and internal/store/postgres/backup.go put it in the backup and the restore. The conformance cases are in the NEW file pkg/store/storetest/approved_reach.go.

The backup and the restore name the column in each grants row. The grants rows that the tests of the store build by hand are in two helpers of pkg/store/storetest: namespacePrincipalGrantRow in pkg/store/storetest/restore_grants.go and DevGrantRow in pkg/store/storetest/devdata_rows.go. Each gets the key "approved_reach" with the empty text "" (an empty reach, the default of the column in both baselines). Nothing else in pkg/store/storetest and pkg/backup builds a grants row: the export of a store writes the column from the baseline, and the grants row of every other test goes through CreateGrant. Without the key, the stage of a backup refuses the row with `row of table "grants" has 14 members, want 15` (the backup reader builds it), which is the failure of TestRestoreConformance and TestDevDataConformance.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The store writes the approved reach with placeholders, in the transaction of the grant, and refuses a reach that is not a sorted set of known actions. | Write a grant through the adapter with an unsorted or unknown pair. Expect refusal and no row. |
| service | The service takes the approved reach from the cover proof only. A server-made grant gets its reach from the store adapter, not from the service. | Build a grant with no proof. Expect refusal. |
| HTTP handler | The access review export encodes the pairs as JSON strings. | Store a pair with control characters in an object name. Expect the escaped text in the export. |
| backup | The restore checks the number of members of each grants row and the form of the column. | Restore a grants row with a malformed approved reach. Expect refusal and no row. |

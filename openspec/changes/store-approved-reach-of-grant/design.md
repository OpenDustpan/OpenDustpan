## Context

The change check-reach-when-grant-membership checks cover inside the write transaction of a grant with a cover proof. This change stores the reach that the proof covered with the grant, so that later changes can compare the current reach of the target with it.

## Decisions

1. **The record.** The approved reach is a sorted set of action and object pairs of the target at the time of the grant, taken from the cover proof in the same transaction. It is written only inside the transaction of the grant that it derives from. A grant of a role with no delegation action stores the empty set. A grant that the server writes outside `Service.Grant` has no cover proof (the first administrator, the temporary site administrator, the demo users, the housekeeping grants `grt-housekeeping-*`). Its reach is computed from the role of the grant at the write, in the same transaction (owner, 2026-12-05). ADR 409 decision 8 applies this rule to the housekeeping grants too, at each write path.
2. **The column.** One text column `approved_reach` on the grants table, with the empty text as its default, in the baseline of each dialect. No new table.
3. **The export.** The access review export lists the approved reach of each grant as a sorted list of pairs.
4. **The store computes the reach of a server-made grant.** For the temporary site administrator (pkg/accesstoken/host.go) and the demo users (internal/localusersvc/demo.go), the store adapter computes the reach from the role in its write transaction. These are `CreateHostRecovery` in internal/store/sqlite/hostrecovery.go and internal/store/postgres/hostrecovery.go, and `CreateGrant` in internal/store/sqlite/access.go and internal/store/postgres/access.go. The service does not compute the reach. When the service gives a reach, the adapter compares it with the computed reach and refuses a difference with no row. The first administrator and the housekeeping grants are written in the store already, so the same rule applies there. The adapter and the conformance tests compute the reach with one NEW exported function of pkg/access, `access.RoleApprovedReach` (NEW), so the test never holds a copied literal. A role with no delegation action gives the empty set, the zero value. The demo roles viewer and admin and every housekeeping role are such roles (pkg/access/roles.go:296, pkg/access/roles.go:392). The role site-administrator of the first administrator and the temporary site administrator holds principal:manage-tokens, so its reach is not empty (pkg/access/roles.go:53).
5. **The reference reach of each writer.** Three writers store the approved reach. Each writer has one reference reach. The adapter refuses, with no row, a given reach that differs from the reference.
   - **`Service.Grant`, non-nil check.** `Service.Grant` always passes a non-nil `GrantCheck` to `CreateGrant` (pkg/access/service.go:409, pkg/access/service.go:411). The check computes the reference in the write transaction. The cover check of main gives no proof in three cases (pkg/access/service.go:1724, Service.checkPrincipalReach): (a) the granter is an administrator (:1728); (b) the object is not a service principal (:1733); (c) the role holds no delegation action (:1733). Cases (a) and (b) include roles with a delegation action. Thus "no proof" never means "empty set". The reference is:
     - A proof exists: the reach of the proof, which is the reach of the target service principal.
     - No proof, the role holds a delegation action, and the object is a service principal (case (a)): the reach of that principal. The check computes it in the transaction with the same reach function as the cover proof. We do not use `access.RoleApprovedReach` here. On a service principal, the role gives only its own actions on that principal, and the approved reach of a token right is the reach of the target (spec, requirement "Token-right grant stores its approved reach"). So an administrator grant and a covered grant of the same role on the same principal store the same kind of value.
     - No proof, the role holds a delegation action, and the object is not a service principal (cases (a) and (b)): `access.RoleApprovedReach` of the role on the object, computed in the transaction. Examples: an administrator grants site-administrator on the installation; a custom role with principal:manage-tokens is granted on a namespace (pkg/access/accesstest/reach.go:458, :1540).
     - The role holds no delegation action (case (c)): the empty set. This is the only case of an empty reference.
   - **Server-made grants, nil check.** The demo seed passes nil (internal/localusersvc/demo.go:277). The first administrator, the temporary site administrator and the housekeeping install write in the store. The reference is `access.RoleApprovedReach` of the role on the object, computed in the transaction. The empty set results only for a role with no delegation action.
   - Thus a grant of site-administrator on the installation stores the same reach through the first-administrator path and through `Service.Grant`. A caller cannot choose a reach with either argument.
   - **The restore.** The restore writes the grants rows with the approved reach of the backup, and checks only the form of the column (the backup row of the layer table). It does not compute the reach again. The approved reach is the record of the approval at grant time. A recompute at restore would replace it with the reach at restore time, and it would remove the record of an edge that grew after the grant. A restore without `server:restore-access` keeps the live access tables, the grants included, so it writes no grants row from the backup (ADR 70 decision 7, ADR 389). A restore with `server:restore-access` can write each grants row and each role of the backup, so a changed approved reach gives that caller no right that it does not have already.

## Contract

Go (pkg/access):

```go
// The element type is the existing HeldAction (pkg/access/reach.go:137):
// one action on one object. coverProof.ApprovedReach (pkg/access/cover.go:22)
// returns []HeldAction already. This change adds no second type for the pair.

// Grant gets one NEW field. This change adds it; existing literals get the zero value (nil, the empty set).
type Grant struct {
	// ... the fields of main (pkg/access/access.go:455)
	ApprovedReach []HeldAction // NEW: sorted by Action, then by Object.String(); no duplicates
}

// RoleApprovedReach gives the sorted pairs of the delegation actions of role on obj.
// A role with no delegation action gives nil (the empty set). (NEW)
func RoleApprovedReach(role Role, obj identity.Object) []HeldAction
```

Field and fills (in this change, with no change of behavior for the filled literals): add the field `ApprovedReach []HeldAction` as the last field of `access.Grant` (pkg/access/access.go:455), with the doc comment above. Set `ApprovedReach: nil` in each keyed `access.Grant{...}` literal that golangci-lint (exhaustruct) requires to be complete, and in no other place. These are 19 literals in 11 files on main:

- e2e/jobs_starter.go:63
- e2e/passkey_signin.go:205
- e2e/signin_token.go:723
- internal/agent/agenttest/connectstore.go:280, 439, 825, 1153, 1184, 1228, 1264, 1281
- pkg/access/accesstest/accesstest.go:206
- pkg/access/accesstest/bench.go:251
- pkg/access/accesstest/bench_protected.go:144
- pkg/accesstoken/accesstokentest/host.go:46
- pkg/firstadmin/firstadmintest/suite.go:637
- pkg/principal/principaltest/breakglass_count.go:708
- pkg/tempadmin/tempadmintest/tempadmintest.go:387, 500

No nolint comment and no lint exclusion. Check: `make test-changed` passes, and `git grep -n "ApprovedReach"` shows the field, its doc comment, the nil fills above and the uses of this change only.

Errors. `CreateGrant` and `CreateHostRecovery` of each adapter return an error that wraps `access.ErrInvalid` (pkg/access/access.go:63) and write no row when the reach is not sorted, has a duplicate pair, or differs from the reference of decision 5. They return an error that wraps `access.ErrUnknownAction` (pkg/access/access.go:96) and write no row when a pair names an action that is not known. The signatures of `Service.Grant`, `CreateGrant` and `CreateHostRecovery` do not change.

Stored schema (internal/store/sqlite/migrations/0168_baseline.sql and internal/store/postgres/migrations/0168_baseline.sql), table `grants`:

| Column | SQLite | PostgreSQL | Value |
| --- | --- | --- | --- |
| `approved_reach` (NEW) | `TEXT NOT NULL DEFAULT ''` | `TEXT NOT NULL DEFAULT ''` | The empty text for the empty set. Otherwise a JSON array of `[action, object]` string pairs, in the order of `ApprovedReach`, with no white space. |

No new key and no new index. The backup grants row has 15 members, with `approved_reach` between `condition` and `created_at_ms`.

API. The existing access-review routes (GET /api/server/access-review, GET /api/server/namespaces/{namespace}/access-review, GET /api/server/namespaces/{namespace}/collections/{collection}/access-review, GET /api/server/namespaces/{namespace}/unit-access-review and GET /api/server/principals/{principal}/access-review) keep their actions, status codes, error codes, paging and ETag. Each grant row gets the field `approvedReach` (NEW): a JSON array of objects `{"action": "<action>", "object": "<object>"}`, in the order of `ApprovedReach`, and `[]` for the empty set.

## Store and backup

The approved reach is a column of the grant, so each adapter and the backup carry it. The files internal/store/sqlite/migrations/0168_baseline.sql, internal/store/postgres/migrations/0168_baseline.sql, internal/store/sqlite/queries.sql, internal/store/postgres/queries.sql, internal/store/sqlite/access.go and internal/store/postgres/access.go write it in the transaction of the grant. pkg/backup/access_tables.go, pkg/backup/portable_tables.go, pkg/backup/devstrip_coverage_test.go, internal/store/sqlite/backup_columns.go and internal/store/postgres/backup.go put it in the backup and the restore. The conformance cases are in the NEW file pkg/store/storetest/approved_reach.go.

The backup and the restore name the column in each grants row. The grants rows that the tests of the store build by hand are in two helpers of pkg/store/storetest: namespacePrincipalGrantRow in pkg/store/storetest/restore_grants.go and DevGrantRow in pkg/store/storetest/devdata_rows.go. Each gets the key "approved_reach" with the empty text "" (an empty reach, the default of the column in both baselines). Nothing else in pkg/store/storetest and pkg/backup builds a grants row: the export of a store writes the column from the baseline, and the grants row of every other test goes through CreateGrant. Without the key, the stage of a backup refuses the row with `row of table "grants" has 14 members, want 15` (the backup reader builds it), which is the failure of TestRestoreConformance and TestDevDataConformance.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The store writes the approved reach with placeholders, in the transaction of the grant, refuses a reach that is not a sorted set of known actions, and refuses a reach that differs from the reference of decision 5. | Write a grant through the adapter with an unsorted or unknown pair. Expect refusal and no row. For each of these grants, give a reach that differs from the reference, the empty set included, and expect refusal and no row: an administrator grants site-administrator on the installation; an administrator grants token-manager on a service principal; a custom role with principal:manage-tokens is granted on a namespace. |
| service | The check of `Service.Grant` computes the reference of decision 5 in the transaction: the proof, the reach of the principal, `access.RoleApprovedReach`, or the empty set for a role with no delegation action only. A server-made grant gets its reach from the store adapter, not from the service. | Build a grant with no proof. Expect refusal. Call `CreateGrant` with a nil check and a reach that differs from the reach of the role, and with a non-nil check and a reach that differs from the proof. Expect refusal and no row for each. Through `Service.Grant`, with a service double that gives the empty set or another wrong reach, send the three grants of the adapter row. Expect refusal and no row for each. |
| HTTP handler | The access review export encodes the pairs as JSON strings. | Store a pair with control characters in an object name. Expect the escaped text in the export. |
| backup | The restore checks the number of members of each grants row and the form of the column. It keeps the approved reach of the backup (decision 5). | Restore a grants row with a malformed approved reach. Expect refusal and no row. |

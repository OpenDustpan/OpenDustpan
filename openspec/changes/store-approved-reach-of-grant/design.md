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
   - **A disabled target.** The grant stays allowed. The reference is the reach that the principal has once it is enabled, computed in the transaction from its stored grants as if it were enabled. An empty reach would hide what the approver allows. This rule applies to the cover proof and to the administrator path. Today the reads of the transaction give no subject for a disabled principal (query `SubjectsOfEnabledCaller`), so both paths give an empty reach. The read of the target needs its own method on `access.ReachReads`, with a conformance test and both adapters. Keep `SubjectsOf` as it is for the granter: a disabled granter must stay refused. The covered path then compares the whole reach of a disabled target in the transaction too.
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
	ApprovedReach []HeldAction // NEW: sorted by Action, then by Object.String(), then by the stable key (unit:<ID>, collection:<ID>); no duplicate stable key
}

// RoleApprovedReach gives the sorted pairs of the delegation actions of role on obj.
// A role with no delegation action gives nil (the empty set). (NEW)
func RoleApprovedReach(role Role, obj identity.Object) []HeldAction
```

Field and fills (in this change, with no change of behavior for the filled literals): add the field `ApprovedReach []HeldAction` as the last field of `access.Grant` (pkg/access/access.go:455), with the doc comment above. Set `ApprovedReach: nil` in each keyed `access.Grant{...}` literal that golangci-lint (exhaustruct) requires to be complete, and in no other place. On main (4386b0d79), golangci-lint (exhaustruct) reports 125 keyed `access.Grant{...}` literals in 86 files when the field is added. 118 literals in 80 files get `ApprovedReach: nil`:

- e2e/jobs_starter.go:63
- e2e/passkey_signin.go:205
- e2e/signin_token.go:723
- internal/agent/agenttest/connectstore.go (280, 439, 825, 1153, 1184, 1228, 1264, 1281)
- internal/agent/connect.go (397, 456)
- internal/api/audit/server_authorizer_test.go:66
- internal/api/pulumi/lease_maker_store_test.go:65
- internal/api/selfservice/authorizer_test.go:102
- internal/api/server/access_test.go:489
- internal/api/server/break_glass_reach_test.go:23
- internal/api/server/installation_reach_test.go:112
- internal/api/server/last_admin_reason_test.go:53
- internal/api/server/localusers_test.go:373
- internal/api/server/lost_maker_test.go (117, 295)
- internal/api/server/namespaces_list_test.go (69, 320, 352)
- internal/api/server/principals_break_glass_floor_test.go:126
- internal/api/server/principals_test.go (1998, 2121, 2164)
- internal/api/server/protected_planted_test.go (36, 74)
- internal/api/server/protected_test.go:105
- internal/api/server/reach_audit_test.go:23
- internal/api/server/review_row_internal_test.go:20
- internal/api/server/review_source_test.go:106
- internal/api/server/review_test.go (604, 613, 741)
- internal/api/server/routes_test.go (635, 640, 644, 648, 658, 662)
- internal/api/server/signin_test.go:1717
- internal/api/trustrules/reach_test.go:26
- internal/localusersvc/demo.go:270
- internal/localusersvc/demo_test.go (357, 518)
- internal/localusersvc/reach_test.go:23
- internal/mfasvc/breakglass_reach_test.go:152
- internal/mfasvc/breakglass_rotate_reach_test.go:209
- internal/servertest/job_token_wiring_test.go:91
- internal/servertest/roundtrips_session_test.go:192
- internal/store/postgres/backup_grant_ids_internal_test.go:122
- internal/store/postgres/backup_grants_internal_test.go:66
- internal/store/postgres/breakglass_namespace_restore_internal_test.go:143
- internal/store/postgres/group_claims_test.go:210
- internal/store/postgres/settings_lock_test.go:90
- internal/store/sqlite/backup_grant_ids_internal_test.go:134
- internal/store/sqlite/backup_grants_internal_test.go:66
- internal/store/sqlite/breakglass_namespace_restore_internal_test.go (152, 189)
- internal/store/sqlite/breakglass_swap_fail_internal_test.go:269
- internal/store/sqlite/group_claims_test.go:187
- pkg/access/access_test.go:321
- pkg/access/accesstest/accesstest.go:206
- pkg/access/accesstest/bench.go:251
- pkg/access/accesstest/bench_caller.go:160
- pkg/access/accesstest/bench_protected.go:144
- pkg/access/agent_grant_test.go (348, 393, 455, 527, 541, 576)
- pkg/access/cover_internal_test.go:78
- pkg/access/installation_reach_internal_test.go:18
- pkg/access/namespace_principal_grant_test.go:23
- pkg/access/race_test.go:575
- pkg/access/review_service.go:442
- pkg/access/review_source_internal_test.go:19
- pkg/access/review_test.go:118
- pkg/access/service.go (704, 742)
- pkg/accesstoken/accesstokentest/host.go:46
- pkg/accesstoken/host.go:181
- pkg/accesstoken/reach_test.go:207
- pkg/backup/restore_breakglass_test.go (215, 497)
- pkg/dustpan/fresh_session_test.go:269
- pkg/dustpan/installation_reach_internal_test.go (240, 250)
- pkg/dustpan/ipallow_access_test.go:78
- pkg/dustpan/lifecycle_internal_test.go:115
- pkg/dustpan/route_actions_test.go:978
- pkg/dustpan/tempadmin_test.go:300
- pkg/firstadmin/firstadmintest/suite.go:637
- pkg/principal/breakglass_add_test.go (283, 398)
- pkg/principal/principaltest/breakglass_count.go:708
- pkg/store/storetest/backup.go (1420, 1429, 1433)
- pkg/store/storetest/break_glass_other_writes.go (263, 369)
- pkg/store/storetest/cover_concurrent.go:613
- pkg/store/storetest/delegation_namespace.go:89
- pkg/store/storetest/lifecycle.go:497
- pkg/store/storetest/maintenance_revocations.go (453, 1156)
- pkg/store/storetest/restore.go:1108
- pkg/store/storetest/restore_access.go (924, 980)
- pkg/store/storetest/restore_access_tempadmin.go:85
- pkg/tempadmin/tempadmintest/tempadmintest.go (387, 500)

The production literals in this list keep nil because the grant has no reach to set at the literal: internal/agent/connect.go and pkg/access/service.go:704 (housekeeping grants) and :742 (the creator grant, role namespace-admin, which is admin) give roles with no delegation action, so the empty set is the reach; pkg/accesstoken/host.go:181 and internal/localusersvc/demo.go:270 pass nil and the store adapter computes the reach (task 2.1b); pkg/access/review_service.go:442 is a review row of a bootstrap admin token, which is not stored.

7 literals in 6 files get a value from another task, not nil:

- pkg/access/service.go:401, the grant of the method Grant of the service: task 2.1 sets the reach from the cover proof.
- internal/store/sqlite/access.go:1228 and internal/store/postgres/access.go:1164, the row scan: task 3.1 reads the column.
- internal/store/sqlite/firstadmin.go:331, internal/store/postgres/firstadmin.go:325, internal/store/sqlite/housekeeping_install.go:56 and internal/store/postgres/housekeeping_install.go:53: task 2.1b sets the reach of the role in the write transaction.

No nolint comment and no lint exclusion. Check: `make test-changed` passes, and `git grep -n "ApprovedReach"` shows the field, its doc comment, the nil fills above and the uses of this change only.

Errors. `CreateGrant` and `CreateHostRecovery` of each adapter return an error that wraps `access.ErrInvalid` (pkg/access/access.go:63) and write no row when the reach is not sorted, has a duplicate pair, or differs from the reference of decision 5. They return an error that wraps `access.ErrUnknownAction` (pkg/access/access.go:96) and write no row when a pair names an action that is not known. The signatures of `Service.Grant`, `CreateGrant` and `CreateHostRecovery` do not change.

Stored schema (internal/store/sqlite/migrations/0168_baseline.sql and internal/store/postgres/migrations/0168_baseline.sql), table `grants`:

| Column | SQLite | PostgreSQL | Value |
| --- | --- | --- | --- |
| `approved_reach` (NEW) | `TEXT NOT NULL DEFAULT ''` | `TEXT NOT NULL DEFAULT ''` | The empty text for the empty set. Otherwise a JSON array of `[action, object]` string pairs, in the order of `ApprovedReach`, with no white space. |

No new key and no new index. The backup grants row has 15 members, with `approved_reach` between `condition` and `created_at_ms`.

API. The existing access-review routes (GET /api/dustpan/v1/access-review, GET /api/dustpan/v1/namespaces/{namespace}/access-review, GET /api/dustpan/v1/namespaces/{namespace}/collections/{collection}/access-review, GET /api/dustpan/v1/namespaces/{namespace}/unit-access-review and GET /api/dustpan/v1/principals/{principal}/access-review) keep their actions, status codes, error codes, paging and ETag. Each grant row gets the field `approvedReach` (NEW): a JSON array of objects `{"action": "<action>", "object": "<object>"}`, in the order of `ApprovedReach`, and `[]` for the empty set.

## Store and backup

The approved reach is a column of the grant, so each adapter and the backup carry it. The files internal/store/sqlite/migrations/0168_baseline.sql, internal/store/postgres/migrations/0168_baseline.sql, internal/store/sqlite/queries.sql, internal/store/postgres/queries.sql, internal/store/sqlite/access.go and internal/store/postgres/access.go write it in the transaction of the grant. The encode and the decode of the column text are in the NEW file internal/store/codec/approved_reach.go, which holds the column encodings that both adapters share, so that the two dialects and the restore read one form. pkg/backup/access_tables.go, pkg/backup/portable_tables.go, pkg/backup/devstrip_coverage_test.go, internal/store/sqlite/backup_columns.go and internal/store/postgres/backup.go put it in the backup and the restore. The conformance cases are in the NEW file pkg/store/storetest/approved_reach.go.

The backup and the restore name the column in each grants row. The grants rows that the tests of the store build by hand are in two helpers of pkg/store/storetest: namespacePrincipalGrantRow in pkg/store/storetest/restore_grants.go and DevGrantRow in pkg/store/storetest/devdata_rows.go. Each gets the key "approved_reach" with the empty text "" (an empty reach, the default of the column in both baselines). Nothing else in pkg/store/storetest and pkg/backup builds a grants row: the export of a store writes the column from the baseline, and the grants row of every other test goes through CreateGrant. Without the key, the stage of a backup refuses the row with `row of table "grants" has 14 members, want 15` (the backup reader builds it), which is the failure of TestRestoreConformance and TestDevDataConformance.

## Layers (defense in depth)

| Layer | Guard | Hostile test |
| --- | --- | --- |
| port adapter | The store writes the approved reach with placeholders, in the transaction of the grant, refuses a reach that is not a sorted set of known actions, and refuses a reach that differs from the reference of decision 5. | Write a grant through the adapter with an unsorted or unknown pair. Expect refusal and no row. For each of these grants, give a reach that differs from the reference, the empty set included, and expect refusal and no row: an administrator grants site-administrator on the installation; an administrator grants token-manager on a service principal; a custom role with principal:manage-tokens is granted on a namespace. |
| service | The check of `Service.Grant` computes the reference of decision 5 in the transaction: the proof, the reach of the principal, `access.RoleApprovedReach`, or the empty set for a role with no delegation action only. A server-made grant gets its reach from the store adapter, not from the service. | Build a grant with no proof. Expect refusal. Call `CreateGrant` with a nil check and a reach that differs from the reach of the role, and with a non-nil check and a reach that differs from the proof. Expect refusal and no row for each. Through `Service.Grant`, with a service double that gives the empty set or another wrong reach, send the three grants of the adapter row. Expect refusal and no row for each. |
| HTTP handler | The access review export encodes the pairs as JSON strings. | Store a pair with control characters in an object name. Expect the escaped text in the export. |
| backup | The restore checks the number of members of each grants row and the form of the column. It keeps the approved reach of the backup (decision 5). | Restore a grants row with a malformed approved reach. Expect refusal and no row. |

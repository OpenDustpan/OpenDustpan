## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Write failing tests for a direct grant, a group grant and a member add, each with a covering and a non-covering caller and each with a revoke that commits between the read and the write, in the NEW file pkg/access/cover_grant_test.go. Check: go test ./pkg/access/... ./pkg/principal/... fails on main, because the cover check of `Service.checkPrincipalReach` (`pkg/access/service.go:1687`) and of `Service.checkGroupReach` (`pkg/principal/service.go:913`) runs before the write, so a revoke that commits between the read and the write does not stop the write
- [ ] 1.2 Write failing conformance tests for concurrent grant, member add and revoke on both adapters, in the NEW conformance file pkg/store/storetest/cover_concurrent.go, which the adapter test files of internal/store/sqlite and internal/store/postgres run. Check: go test -timeout 60m ./pkg/store/... fails on main, because the store port of `pkg/principal/store.go` has no check of the cover inside the write transaction (`internal/store/postgres/principals.go:512` runs the member add with no cover read). The file also holds the lock-wait case. On PostgreSQL it holds the lock of the scope @server on a second connection, runs each writer of grants, roles, memberships, principals, groups and collections with a short context deadline, and expects the context error and no row for each. The writers include `DeleteCollection`, `SetUnitCollection`, the purge of a unit, `RestoreStack` and `RestoreWorkspace`. Removing the lock from one writer must make the case fail on PostgreSQL. SQLite has no advisory lock: its writers are serialized by `_txlock=immediate` (internal/store/sqlite/access.go:1187), so the SQLite form holds a write transaction on a second connection and expects the same context error and no row, and the proof that removes a lock applies to PostgreSQL only

## 2. Implementation

- [ ] 2.1 Add the cover proof, the check inside the write transaction and the approved reach in pkg/access/service.go, pkg/principal/service.go (AddMember, line 529) and the store port of pkg/principal/store.go, with conformance cases in the NEW file pkg/principal/principaltest/cover_member_add.go. Check: go test ./pkg/access/... ./pkg/principal/... passes

## 3. Store adapters and backup

- [ ] 3.1 Add the approved reach column to both adapters. Edit internal/store/sqlite/access.go and internal/store/postgres/access.go, add the column to internal/store/sqlite/migrations/0168_baseline.sql and internal/store/postgres/migrations/0168_baseline.sql, and the queries in name order to internal/store/sqlite/queries.sql and internal/store/postgres/queries.sql. In internal/store/postgres/collections.go and internal/store/postgres/lifecycle.go, move `DeleteCollection`, `SetUnitCollection`, the purge of a unit, `RestoreStack` and `RestoreWorkspace` (signatures stay) from `inFencedAuditedTx` to `inLockedFencedAuditedTx`. Keep READ COMMITTED and the lock order of design decision 2 (write lock, scope @server lock, namespace row, cover reads, write, audit append); add no retry, no serializable option and no new error. Regenerate the generated query code with `make generate`; never edit it by hand. Check: go test -timeout 60m ./internal/store/sqlite/... ./internal/store/postgres/... -run 'TestAccessConformance' passes
- [ ] 3.2 Put the column in the backup and in the restore: pkg/backup/access_tables.go, pkg/backup/portable_tables.go, internal/store/sqlite/backup_columns.go and internal/store/postgres/backup.go. Record the column in pkg/backup/devstrip_coverage_test.go (strip or keep, with a reason). Add `"approved_reach": ""` between "condition" and "created_at_ms" in the two grants row builders of pkg/store/storetest: namespacePrincipalGrantRow (pkg/store/storetest/restore_grants.go) and DevGrantRow (pkg/store/storetest/devdata_rows.go). Check: go test -timeout 60m ./pkg/backup/... passes, and go test -timeout 60m ./internal/store/sqlite/... ./internal/store/postgres/... -run 'TestRestoreConformance|TestDevDataConformance' passes on sqlite and postgres

## 4. Side effects (computed from main)

- [ ] 4.1 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 5. Definition of done

- [ ] 5.1 Add e2e steps in the NEW file e2e/cover_grant_test.go with a site administrator access token, through the existing routes POST /api/server/grants and POST /api/server/groups/{id}/members, and read the approved reach from GET /api/server/principals/{id}/access-review. Check: make e2e passes.
- [ ] 5.2 Add a section about the approved reach and the refusal text to docs/guides/principals-and-groups.md, and walk the user path from it. Check: make docs-lint passes
- [ ] 5.3 Run the full check. Check: make check with zero findings. Confirmed by: CI (the agent runs the fast checks only)

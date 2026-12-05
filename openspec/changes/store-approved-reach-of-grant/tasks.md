## 0. Confirm against the code first

- [ ] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and confirm that the cover proof of the change check-reach-when-grant-membership is on main. Record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [ ] 1.1 Write failing conformance tests for the approved reach in the NEW file pkg/store/storetest/approved_reach.go, which the adapter test files of internal/store/sqlite and internal/store/postgres run: a direct grant and a group grant store the approved reach of the proof, a grant with no delegation action stores the empty set, and an unsorted or unknown pair is refused with no row. Check: go test -timeout 60m ./internal/store/sqlite/... ./internal/store/postgres/... -run 'TestAccessConformance' fails on main, because the grants table has no approved reach column

## 2. Implementation

- [ ] 2.1 In pkg/access/service.go, set the NEW field `ApprovedReach` of the grant from the cover proof in `Service.Grant`, before the store write. The field lands first in a mechanical preflight (the type change and a fill of every grant literal with the zero value); this task sets it on the grant write path only, and the store write keeps its signature. The callers of `Service.Grant` are in the scope of this task. Update each one that a test of this task shows must change: internal/agent/connect.go, internal/agent/connectstore.go, internal/api/pulumi/lease_maker_store_test.go, internal/mfasvc/breakglass_reach_test.go, pkg/access/accesstest/bench_caller.go, pkg/access/accesstest/moves.go. Check: go test ./pkg/access/... passes

## 3. Store adapters and backup

- [ ] 3.1 Add the approved reach column to both adapters. Edit internal/store/sqlite/access.go and internal/store/postgres/access.go, add the column to internal/store/sqlite/migrations/0168_baseline.sql and internal/store/postgres/migrations/0168_baseline.sql, and the queries in name order to internal/store/sqlite/queries.sql and internal/store/postgres/queries.sql. Regenerate the generated query code with `make generate`; never edit it by hand. Check: go test -timeout 60m ./internal/store/sqlite/... ./internal/store/postgres/... -run 'TestAccessConformance' passes
- [ ] 3.2 Put the column in the backup and in the restore: pkg/backup/access_tables.go, pkg/backup/portable_tables.go, internal/store/sqlite/backup_columns.go and internal/store/postgres/backup.go. Record the column in pkg/backup/devstrip_coverage_test.go (strip or keep, with a reason). Add `"approved_reach": ""` between "condition" and "created_at_ms" in the two grants row builders of pkg/store/storetest: namespacePrincipalGrantRow (pkg/store/storetest/restore_grants.go) and DevGrantRow (pkg/store/storetest/devdata_rows.go). Check: go test -timeout 60m ./pkg/backup/... passes, and go test -timeout 60m ./internal/store/sqlite/... ./internal/store/postgres/... -run 'TestRestoreConformance|TestDevDataConformance' passes on sqlite and postgres

## 4. Side effects (computed from main)

- [ ] 4.1 Add the approved reach to the access review export in internal/api/server/review.go (the access-review routes). Check: go test ./internal/api/server/... passes
- [ ] 4.2 Regenerate `internal/api/apidesc/openapi.json` (`go test ./pkg/dustpan -run TestAPIDescriptionGolden -update-api-description`) and then the clients (`make clients-generate`). Never edit a generated file by hand. Check: the named files change in the same pull request. Confirmed by: the driver's gates.

## 5. Definition of done

- [ ] 5.1 Add e2e steps in the NEW file e2e/approved_reach_test.go with a site administrator access token: make a grant through POST /api/server/grants and read the approved reach from GET /api/server/principals/{id}/access-review. Add also, through POST /api/server/grants and POST /api/server/groups/{id}/members, a grant and a member add from a caller whose reach does not cover the target, each refused with 403. Check: make e2e passes.
- [ ] 5.2 Add a section about the approved reach, and the refusal text of a grant and of a member add, to docs/guides/principals-and-groups.md, and walk the user path from it. Check: make docs-lint passes
- [ ] 5.3 Run the full check. Check: make check with zero findings. Confirmed by: CI (the agent runs the fast checks only)

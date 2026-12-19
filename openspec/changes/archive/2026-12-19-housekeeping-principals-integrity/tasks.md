## 0. Confirm against the code first

- [x] 0.1 Read each fact of "What main already does" at its file and line on the current main. Read the code of `housekeeping-principals-install` on main too: `CreateNamespaceWithGrants` in `internal/store/sqlite/access.go` and `internal/store/postgres/access.go`, and `housekeepingNamespaceGrants` in `pkg/access/service.go`. Record each difference in the pull request body. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests first

- [x] 1.1 SECURITY. Stage tests, one table of the hostile rows of the design document for each dialect: NEW `internal/store/sqlite/backup_housekeeping_principals_internal_test.go` and NEW `internal/store/postgres/backup_housekeeping_principals_internal_test.go`, each with `t.Parallel()`. Each case stages a backup that holds the row, and the stage returns the existing backup sentinel ErrCorrupt (read, not changed). One case stages an unchanged export and passes. Check: `go test ./internal/store/sqlite -run TestCheckStagedHousekeepingPrincipals -count=1` fails on main, because NEW `checkStagedHousekeepingPrincipals` does not exist (`internal/store/sqlite/backup.go:954` calls no such check).
- [x] 1.2 SECURITY. Test changed, missing and deleted principals and mismatched grants on both namespace creation paths. Check the rollback of the namespace, grants, default placement and success entries. The service records one server denial with the intended principal ID. Check both stores with `TestAccessConformance/housekeeping_integrity`, the service with `TestCreateNamespaceChangedHousekeepingPrincipal` and the locked route with `TestNamespaceCreateLockedHousekeepingRefusal`.
- [x] 1.3 SECURITY. Reserved subject tests: NEW `pkg/principal/housekeeping_reserved_test.go` (the create of a principal with `housekeeping:x`, the delete of a `builtin` principal, and a revoke of its grant that still works; the signatures of these methods do not change), and a handler case in `internal/api/server/principals_test.go` that expects the existing answer for `reserved subject`. Check: the tests fail on main, because `DeletePrincipal` (pkg/principal/service.go:399) refuses only the namespace service subject, with `refuseNamespaceServiceSubject` at pkg/principal/service.go:405 (defined at pkg/principal/principal.go:405), and the NEW test file `pkg/principal/housekeeping_reserved_test.go` does not exist on main.
- [x] 1.4 Conformance case "a grant with no ID is ErrInvalid" for `CreateNamespaceWithGrants` in `pkg/access/accesstest/accesstest.go`. Check: after the case is in, removing the guard `grants[i].ID == ""` in the SQLite store fails `TestAccessConformance`.

## 2. Build

- [x] 2.1 Add NEW `principal.IsBuiltinHousekeeping` in `pkg/principal/housekeeping.go` (design decision 1). Check: the unit test of the function passes for each purpose and fails for each changed field.
- [x] 2.2 Add `checkStagedHousekeepingPrincipals` to `internal/store/sqlite/backup_housekeeping_principals.go` and `internal/store/postgres/backup_housekeeping_principals.go` (NEW files), and call it in `checkStagedRows` of each dialect (`internal/store/sqlite/backup.go`, `internal/store/postgres/backup.go`). Add the defense-in-depth comment. Check: 1.1 passes.
- [x] 2.3 Check the live built-in principal and its purpose for each initial housekeeping grant in the namespace creation transaction in both stores. Keep the existing method signatures. After rollback, the access service records the denial. The locked route skips a second denial for the same refusal. Check the cases in 1.2 and the read failures and purpose mismatch in `TestNamespaceHousekeepingRead`.
- [x] 2.4 Reserve the prefix `housekeeping:` and refuse the delete of a `builtin` principal (design decisions 5 and 6) in `pkg/principal/principal.go` and `pkg/principal/service.go`. Check: 1.3 passes.
- [x] 2.5 Add one row to the table of restore errors in `docs/guides/backup-restore-upgrade.md`. Check: `make docs-lint` passes.

## 3. Side effects (computed from main)

- [x] 3.1 Regenerate the generated files that the change touches with `make generate`. Never edit a generated file by hand. Check: `make generate` leaves no diff. Confirmed by: the driver's gates.

- [x] 3.2 Known gap, not in this change: `UpdatePrincipal` can still disable a `builtin` housekeeping principal. This change keeps that behavior. A later change decides whether to refuse it. Check: an issue records the gap. Done: issue #5398.

## 4. Definition of done

- [x] 4.1 E2e: `POST /api/dustpan/v1/restores` with the bootstrap admin token, for a backup in which a housekeeping row is changed, in `e2e/backup_cross_test.go`, expects the refusal `backup data is corrupt`. Check: `make e2e` passes.
- [x] 4.2 Full check. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).

## Restore verification

- [x] 1.1 and 2.2. Both stores reject corrupt portable exports and changes after staging. SQLite calls the check in `checkStagedRows`. PostgreSQL calls it in `checkStaged`. Both check again before the swap.
- [x] 2.5. The restore guide lists the error and the recovery step. `make docs-lint` passes.
- [x] 4.1. The focused binary test covers the bootstrap administrator on SQLite. The POST returns 202. The worker reports `backup data is corrupt` and leaves the live principal unchanged. CI runs the full `make e2e` check (`TestRestoreRefusesChangedHousekeepingPrincipal` in `e2e/backup_cross_test.go`).
- [x] 2.2a. PostgreSQL: `TestSwapLocksStagedHousekeepingPrincipals` holds the swap after its checks and proves that the share lock on the staged principals blocks an UPDATE from another connection (lock timeout `55P03`). The test fails when the lock is removed.
- [x] 2.2b. Follow-up, not in this change: on SQLite, run `checkStagedHousekeepingPrincipals` in the fence transaction on the work file before commit, so that the checked bytes are the renamed bytes, and open the fenced file through `openPrivate` with `refuseWide`. The fence connection uses `journal_mode(delete)` and an ATTACH of the live file, and in a swap that keeps access the work file holds the live access rows. So the change needs its own design. Recorded in issue #5399.

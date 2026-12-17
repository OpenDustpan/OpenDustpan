## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. failing tests

- [ ] 1.1 Add failing store test in pkg/store/storetest/restore_worker_cases.go:534 (func workerRig.failoverVersion) for start with staging name and failover version bump on SQLite and PostgreSQL. Check: TestRestoreStartStoresStagingName fails on main, passes after.
- [ ] 1.2 Add failing test in NEW file pkg/backup/restore_fenced_steps_test.go for copy, swap, drop-old, and cleanupStage with stale fencing token refused. Check: TestRestoreFencedStepsRefuseStaleToken fails on main, passes after.
- [ ] 1.3 Add failing test in NEW file internal/store/postgres/restore_dropold_test.go for drop-old with 5 s lock wait and backoff retry. Check: TestRestoreDropOldRetriesOnLockTimeout fails on main, passes after.
- [ ] 1.4 Add failing tests in internal/servertest/restore_lease_test.go for 409 restore.running and 403 restore.forbidden on start and cancel. The tests call route `ANY /api/dustpan/v1/restores` with an access token. Check: TestRestoreSecondStartAnswers409 and TestRestoreStartWithoutRightAnswers403 fail on main, pass after.

- [ ] 1.5 SECURITY. Add hostile test TestRestoreStagingNameHostileInputRefused in pkg/backup/restore_fenced_steps_test.go. The test sends a staging name with path separators, dot segments and SQL text straight to the staging name layer. Check: the name is refused, it is never used as path or SQL, and the stored name keeps the form restore-staging-<restore-id>. The test fails on main and passes after.
- [ ] 1.6 SECURITY. Add hostile test TestRestoreCancelRefusedAfterRightRevoked in pkg/backup/restore_fenced_steps_test.go. The test starts a restore, revokes the restore right, then calls cancel. Check: cancel is refused with restore.forbidden and the restore row does not change. The test fails on main and passes after.

- [x] 1.7 Exercise the staging port on SQLite and PostgreSQL with invalid names and claim tokens. Check: `TestRestoreConformance/staging_refuses_invalid_restore_names_before_loading_data`. The current stores derive their own names from the restore ID and claim token. Task 1.5 still names a different storage format.
- [x] 1.8 Check the live cancel route after the authorizer revokes the restore right. Check: `TestRestoreCancelRefusedAfterRightRevoked` gets 403, verifies the unchanged restore and no successful cancel audit entry, then sees the restore succeed. The API returns `access.denied`. The distinct codes in 1.4 and 1.6 are absent from the catalog.

## 2. work

- [ ] 2.1 Change pkg/store/<dialect>/migrations/<NNNN>_baseline.sql of each dialect in place with staging-name column; run `make generate`. Check: `go test -race ./pkg/store/... -run Restore -timeout 60m` passes. Confirmed by: the driver's gates.
- [ ] 2.2 Wire durable kind restore with fenced steps and non-failing start in internal/store/postgres/restore_operation.go:100 (func fencedRestore) on `ANY /api/dustpan/v1/restores` with access token. Check: `go test -race ./pkg/backup/...` passes on `ANY /api/dustpan/v1/restores` with access token.
- [ ] 2.3 Prove takeover with 2 instances in `internal/servertest` on `ANY /api/dustpan/v1/restores/{}` with access token. Check: Kill holder during copy and swap in `internal/servertest` on `ANY /api/dustpan/v1/restores/{}` with access token shows taker success.
- [ ] 2.5 SECURITY. Build the staging name layer in pkg/backup/service.go: NEW func restoreStagingName builds restore-staging-<restore-id> from a checked restore ID and refuses any other form. Check: TestRestoreStagingNameHostileInputRefused passes.
- [ ] 2.4 Add the NEW error code restore.lock-wait to the restore codes of the catalog in internal/errcode/catalog_restore.go, with its message and the one command that helps, and its row in internal/errcode/catalog_test.go. Check: `go test ./internal/errcode/...`
- [ ] 2.6 Add the line of each NEW error code (the code and its arguments, as `TestNewCodesHaveTheirLine` prints it) in its place in the name order: `restore.worker-absent` in `internal/errcode/testdata/catalog/restore.txt`; `restore.running` in `internal/errcode/testdata/catalog/restore.txt`; `restore.forbidden` in `internal/errcode/testdata/catalog/restore.txt`. No route: the test reads the catalog only. Check: `go test ./internal/errcode/ -run TestNewCodesHaveTheirLine -count=1` passes.

## 3. Side effects (computed from main)

- [ ] 3.1 Set the round-trip budgets of each request flow that the change adds or changes, in `internal/servertest/roundtrips_conflict_test.go`, `internal/servertest/roundtrips_model_test.go`, `internal/servertest/roundtrips_test.go`. Check: the named files change in the same pull request
- [x] 3.2 Not applicable: this change adds no ADR, so `docs/adr/INDEX.md` does not change.

## 4. definition of done

- [ ] 4.1 Wire route ANY /api/dustpan/v1/restores with authorization actions and worker check with access token. Check: `GET ANY /api/dustpan/v1/restores/{}` with access token shows fenced steps and staging name.
- [ ] 4.2 Add e2e step in NEW file e2e/restore_kill_test.go against real directory with kill during restore on `ANY /api/dustpan/v1/restores` with access token. Check: E2e step on `ANY /api/dustpan/v1/restores` with access token kills holder during restore and restore ends succeeded on taker.
- [ ] 4.3 Write docs page for several-instances restore path. Check: Docs page for durable restore in docs/guides/several-instances.md runs each command as written. `make docs-lint` passes on each edited guide.
- [ ] 4.4 Run usability check and `make check` with zero findings. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).

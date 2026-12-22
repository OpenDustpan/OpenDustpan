## 0. Confirm against the code first

- [x] 0.1 Confirm against the code first: read each fact of "What main already does" at its file, line and function on the current main, and record each difference in the pull request body before the first test. Check: the pull request body lists the differences, or says that there are none.

## 1. Failing tests

- [x] 1.1 Add the failing e2e step for kill during backup of at least 500 MB in e2e/ha_kill_test.go (NEW func TestHaKillBackupTakeover). Check: TestHaKillBackupTakeover fails on main; calls ANY /api/dustpan/v1/backups/{} with an access token.
- [x] 1.2 Add failing tests for survivor stop, database-gap renewal and resume of a partial copy in pkg/backup/service_durable_guard_test.go (NEW func TestHaKillBackupSurvivorCrash). Check: TestHaKillBackupSurvivorCrash fails on main; reclaim read through ANY /api/dustpan/v1/backups/{} with an access token.

## 2. Wiring and docs

- [x] 2.1 Add a throttled blob seed helper for the 500 MB backup in e2e/ha_kill_test.go (NEW func seedThrottledBlobs). The helper seeds blobs through the proxy and starts the backup on ANY /api/dustpan/v1/backups/{} with an access token. Check: The fixture seeds 500 MB and the copy still runs at kill time.
- [x] 2.2 Expose the NEW field expiryCount on the durable operation with the same name on backup status and backup check output, in internal/cli/client/backup.go and internal/cli/client/backup_check.go. Check: Operation shape and ANY /api/dustpan/v1/backups/{} and ANY /api/dustpan/v1/backups/{}/check return the same NEW field expiryCount with an access token.
- [x] 2.3 Document the measured takeover time with its date and no service level wording. Check: docs/guides/high-availability.md lists the figure with date. `make docs-lint` passes on each edited guide.

## 3. Definition of done

- [x] 3.1 Run HA step 3: kill, succeeded within the lease period plus 60 seconds, backup check complete, one expiry. Check: `make e2e-ha` passes the step on PostgreSQL with an S3 target, using ANY /api/dustpan/v1/backups/{} and its check route with an access token. `make e2e-ha` runs TestHaKillBackupTakeover, which skips without `E2E_BLOBS=s3`. The e2e-ha-nightly workflow runs the test in its own step with `E2E_BLOBS=s3` and a MinIO service, and fails when the test does not pass. The box stays open until that nightly run passes. Passed on 17 December 2026 in run 50025736075: `--- PASS: TestHaKillBackupTakeover (116.04s)`.
- [x] 3.2 Agent pre-run (human run-through in person-steps (kill-during-backup 3.2)): Run the usability check from the docs page alone. Check: The Operator completes the path from the docs page and each error names one command. Record the transcript in the pull request body.
- [x] 3.3 Run the full gate. Check: `make check` reports zero findings. Confirmed by: CI (the agent runs the fast checks only).

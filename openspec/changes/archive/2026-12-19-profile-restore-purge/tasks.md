## 1. Store port

- [x] 1.1 `profiletest` cases for the restore, the list of deleted profiles, the expired list, the purge, the settings, `ErrInUse`, the deletion protection and the fence, before the adapters, with the memory store. Check: `go test -run TestMemoryStore ./pkg/profile/profiletest/`.
- [x] 1.2 The store refuses a delete of a profile in use and of a protected profile in the transaction of the delete (defense in depth under the service). Removal test: `testDeleteInUse` and `testDeletionProtection` in each adapter. Check: `TestProfileConformance` on SQLite and PostgreSQL.
- [x] 1.3 SQLite and PostgreSQL: the columns `purge_after_ms` and `deletion_protection` and the index in both baselines, queries through sqlc, the purge of the revisions, the reads, the sessions and the data key in one transaction. Check: `go test -race -timeout 60m -run TestProfileConformance ./internal/store/sqlite/ ./internal/store/postgres/`.
- [x] 1.4 The backup column lists, the portable spec and the backup round trip with a deleted profile that a restore brings back. Check: `go test -timeout 60m -run 'TestBackup|TestPortable' ./internal/store/sqlite/ ./internal/store/postgres/` and `go test -run 'TestRoundTripsOfBackup$' ./internal/servertest/`.

## 2. Service

- [x] 2.1 `Delete` refuses a profile in use (`*InUseError`) and a protected profile, and writes an audit entry with the outcome failure for each refusal, also when the store refuses. Removal test: the rows "the service check removed" of `TestDeleteRefusals`. Denial entry test: the row "no profile:manage" of `TestDeleteRefusals` (the route wrapper writes the denied entry, task 4.2). Check: `go test -race -run 'TestDelete' ./pkg/profile/profiletest/`.
- [x] 2.2 `Restore` needs `profile:manage` and a `prf-` ID, and writes an audit entry for each refusal of the store. Removal test: the row "a name in place of an ID" of `TestRestore`. Check: `go test -race -run TestRestore ./pkg/profile/profiletest/`.
- [x] 2.3 `SetSettings` needs `profile:manage` and records the old and the new value. `ListDeleted` needs `profile:read`. `Config.Retention` comes from `--soft-delete-retention`. Check: `go test -race -run 'TestSetSettings|TestDeleteSetsTheRecoveryWindow|TestNewServiceRefuses' ./pkg/profile/profiletest/`.
- [x] 2.4 The error codes `profile.in-use` and `profile.deletion-protected` and their HTTP status. Check: `go test -run TestDeleteInUseAnswers ./internal/api/profile/` and `go test ./internal/errcode/`.

## 3. Purge schedule

- [x] 3.1 The housekeeping purpose `profile-purge`, the action `profile:purge` and the namespace role `housekeeping-profile-purge`, with its grant at each namespace creation. Check: `go test ./pkg/principal/ ./pkg/access/... ./pkg/identity/` and `go test -run TestAccessConformance ./internal/store/sqlite/ ./internal/store/postgres/`.
- [x] 3.2 `Service.Purge` purges each expired profile as the housekeeping principal, checks `profile:purge` on each namespace and writes a denied entry for a refusal. Removal test and denial entry test: `TestPurgeNeedsTheGrant`. Check: `go test -race -run TestPurge ./pkg/profile/profiletest/`.
- [x] 3.3 The schedule `profile.retention-expiry` in the server. Check: `go test -run TestJobScheduleProfileRetentionExpiryLists ./pkg/dustpan/` and `go test -run TestComponentOnlyMatchesReaders ./cmd/opendustpan/`.

## 4. HTTP, notifications, docs and e2e

- [x] 4.1 The notification types `profile.deleted` and `profile.restored`, sent after the write. Check: `go test -run TestDeleteAndRestoreNotify ./pkg/profile/profiletest/`.
- [x] 4.2 The routes `GET /deleted-profiles`, `POST /profiles/{profile}/restore`, `GET` and `PATCH /profiles/{profile}/settings`, with their actions, in the route test, with the `%2F` cases. Check: `go test ./internal/api/profile/` (`TestLifecycleAnswers`, `TestSettingsAnswers`, `TestRoutesDeclareActions`, `TestRoutesEnforceDeclaredActions`, `TestHeaderFlagsMatchTheHandler`) and `go test -run TestAPIDescription ./pkg/dustpan/`.
- [x] 4.3 `docs/reference/profiles-api.md`, section "Backups and deletes". Check: `make docs-lint`.
- [x] 4.4 The e2e profiles step deletes, lists, restores and opens the profile. Check: `go test -tags e2e -run TestProfilesAPI ./e2e/`.
- [x] 4.5 `GLOSSARY.md`: the terms "Deleted profile" and "Deletion protection" with their _Avoid_ lines, and the profile in "Retention period" and "Retention expiry". Check: `make docs-lint`.

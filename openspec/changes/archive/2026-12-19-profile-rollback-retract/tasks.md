## 1. Store port

- [x] 1.1 `profiletest` cases for `Retract` before the adapters: the retract moves the tags; a retract of the newest revision fails; stale reads, invalid retracts, a tag on a retracted revision, a stale fence and a bad audit entry. Check: `go test -run TestMemoryStore ./pkg/profile/profiletest/`.
- [x] 1.2 The store refuses the newest revision, a stale newest revision, other tags, a retracted replacement, a second retract and a tag on a retracted revision (defense in depth under the service). Removal test: `testRetractNewest`, `testRetractStale`, `testRetractInvalid`, `testRetractTagRefused`. Denial entry test: the store writes no entry for a refusal (`testRetractFenced`); the service writes the denied entry (2.1). Check: `TestProfileConformance` on SQLite and PostgreSQL.
- [x] 1.3 SQLite and PostgreSQL: table `profile_retractions`, queries through sqlc, `backup.Tables`, the portable spec, the dev strip decision and the backup round trip. Check: `go test -race -timeout 60m -run 'TestProfileConformance|TestBackupConformance' ./internal/store/sqlite/ ./internal/store/postgres/` and `go test -run 'TestRoundTripsOfBackup$' ./internal/servertest/`.

## 2. Service

- [x] 2.1 `Retract` refuses no reason, the newest revision, a missing replacement, a caller with no `profile:manage`, and a tag move that is a routing change with no `profile:open`, before the store. Removal test: `TestRetractRefusals`. Denial entry test: the routing row of `TestRetractRefusals` reads the entry with the outcome denied. Check: `go test -run TestRetractRefusals ./pkg/profile/profiletest/`.
- [x] 2.2 A retract moves the tags, writes its audit entry and sends `profile.revision-retracted`; nobody imports, tags, rolls back to or reveals a retracted revision. Removal test: `TestRetractMovesTags` (the reveal row reads the failure entry). Check: `go test -run 'TestRetractMovesTags|TestRetractNeedsNoOpenWithNoTag' ./pkg/profile/profiletest/`.
- [x] 2.3 `Rollback` saves an earlier document, and refuses the newest, a missing or retracted revision, a stale base, and a routing change with no `profile:open`. Removal test: `TestRollback`. Denial entry test: `TestRollbackRoutingChangeIsAudited`. Check: `go test -run TestRollback ./pkg/profile/profiletest/`.

## 3. HTTP, docs and e2e

- [x] 3.1 The rollback and retract routes with their actions, the route test with `%2F`, the header flags and the description. Check: `go test -run 'TestRetractAndRollbackAnswers|TestRoutes|TestHeaderFlags' ./internal/api/profile/` and `go test -run TestAPIDescriptionDrift ./pkg/dustpan/`.
- [x] 3.2 The HTTP layer answers each refusal with its status and code, and audits a denied rollback. Removal test: `TestRetractAnswers`. Denial entry test: `TestRollbackRoutingDenialIsAudited`. Check: `go test -run 'Retract|Rollback' ./internal/api/profile/`.
- [x] 3.3 `docs/reference/profiles-api.md` has the sections "Rollback" and "Retract". Check: `make docs-lint`.
- [x] 3.4 The e2e profiles step rolls back, retracts, and refuses a retract of the newest revision and a rollback to a retracted revision. Check: Confirmed by: CI (`make e2e`).

## 1. Domain

- [x] 1.1 `ParseTagName`, `TagMove.Check` and `At.Check` refuse a name that is not valid, `latest` for a move, a negative revision and an `At` with a number and a tag. Check: `go test -run 'TestMemoryStore/.*tag' ./pkg/profile/profiletest/`.

## 2. Store port

- [x] 2.1 `profiletest` cases for `Tags`, `SetTag` and a read by a tag, before the adapters, with the memory store. Check: `go test -run TestMemoryStore ./pkg/profile/profiletest/`.
- [x] 2.2 The store refuses `latest`, a bad name, a stale `From`, a 33rd tag, a stale fence and a bad audit entry (defense in depth under the service). Removal test: `testTagInvalid`, `testTagStale`, `testTagLimit`, `testTagFenced` in each adapter. Denial entry test: the store writes no entry for a refused move (`testTagFenced`); the service writes the denied entry (3.1). Check: `TestProfileConformance` on SQLite and PostgreSQL.
- [x] 2.3 SQLite and PostgreSQL: table `profile_tags` in both baselines, queries through sqlc, `backup.Tables`, the portable spec, the dev strip decision and the backup round trip. Check: `go test -race -timeout 60m -run 'TestProfileConformance|TestBackup' ./internal/store/sqlite/ ./internal/store/postgres/` and `go test -run 'TestRoundTripsOfBackup$|TestRoundTripsOfRestoreWithSwapConflict' ./internal/servertest/`.

## 3. Service

- [x] 3.1 `SetTag` refuses `latest`, a bad name, an unknown revision or tag, a caller with no `profile:write`, and a routing change with no `profile:open`. Removal test: `TestSetTagRefusals`. Denial entry test: the row "a routing change with no profile:open" of `TestSetTagRefusals` reads the entry with the outcome denied. Check: `go test -race -run 'TestSetTag' ./pkg/profile/profiletest/`.
- [x] 3.2 Each change of a tag writes an audit entry with the revision before and after, and sends `profile.tag-changed`. Check: `go test -run TestSetTagLifecycle ./pkg/profile/profiletest/`.
- [x] 3.3 A save resolves an import of a tag to its revision, and refuses a tag that does not exist. Check: `go test -run 'TestSaveReadsTag|TestSaveReadChecks' ./pkg/profile/profiletest/`.

## 4. HTTP, docs and e2e

- [x] 4.1 The tag routes with their actions, the route test with `%2F` and the description. Check: `go test -run 'TestEscapedSlashNames|TestRoutes|TestHeaderFlags' ./internal/api/profile/` and `go test -run TestAPIDescriptionDrift ./pkg/dustpan/`.
- [x] 4.2 The HTTP layer answers each refusal with its status and error code, and audits a routing denial. Removal test: `TestTagAnswers`. Denial entry test: `TestTagRoutingDenialIsAudited`. Check: `go test -run 'TestTag' ./internal/api/profile/`.
- [x] 4.3 `docs/reference/profiles-api.md` has the section "Tags". Check: `make docs-lint`.
- [x] 4.4 The e2e profiles step tags a revision, reads it by the tag, moves and deletes the tag. Check: Confirmed by: CI (`make e2e`).

## 1. Domain

- [x] 1.1 The document check refuses a read of another profile that is not a string literal, an empty name, a tag that breaks the tag rule and revision 0. Check: `go test -run 'TestReferencesRefused|TestReferences' ./pkg/profile/`.
- [x] 1.2 `CheckReads` refuses an ID that is not valid, a duplicate, an order that is not ascending and the profile itself. Removal test: `TestCheckReads`. Check: `go test -run TestCheckReads ./pkg/profile/`.

## 2. Store port

- [x] 2.1 `profiletest` cases for `Revision.Reads` and `Store.Referrers` before the adapters, with the memory store. Check: `go test -run TestMemoryStore ./pkg/profile/profiletest/`.
- [x] 2.2 The store refuses reads that are not valid or that name no live profile of the namespace (defense in depth under the service). Removal test: `testReadsRefused` in each adapter. Check: `TestProfileConformance` on SQLite and PostgreSQL.
- [x] 2.3 SQLite and PostgreSQL: table `profile_references` in both baselines, queries through sqlc, `backup.Tables`, the portable spec and the backup round trip. Check: `go test -race -timeout 60m -run 'TestProfileConformance|TestBackupConformance' ./internal/store/sqlite/ ./internal/store/postgres/`.

## 3. Service

- [x] 3.1 `Create` and `Save` resolve each read, refuse an unknown profile, tag or revision, a cycle and a depth above 16, and require `profile:open` on each new read. Removal test and denial entry test: `TestSaveReadChecks` (each row checks the audit entry and its outcome, `denied` for a missing `profile:open`). Check: `go test -race -run 'TestSaveRead|TestSaveKept' ./pkg/profile/profiletest/`.

## 4. HTTP, docs and e2e

- [x] 4.1 The save routes answer each refusal with its status and error code. Check: `go test -race -run TestSaveReadChecksAnswers ./internal/api/profile/`.
- [x] 4.2 `docs/reference/profiles-api.md` lists the refusals and the new errors. Check: `make docs-lint`.
- [x] 4.3 The e2e profiles step refuses an unknown import and a cycle. Check: `go test -tags e2e -run TestProfilesAPI ./e2e/`.

## 1. Line diff

- [x] 1.1 `internal/textdiff` answers the lines of a diff, rebuilds both texts, and bounds the edits. Check: `go test -run 'TestLines|TestUnified' ./internal/textdiff/`.

## 2. Diff service

- [x] 2.1 `Diff` refuses two namespaces before any read, and passes the refusals of the reads (no `profile:read`, a reveal with no `profile:open` or no fresh check, a revision that does not exist). Removal test: `TestDiffRefusals`. Denial entry test: `TestDiffRefusals` reads the denied reveal entry. Check: `go test -run TestDiffRefusals ./internal/profilediff/`.
- [x] 2.2 `Diff` answers the change of each secret path with no value, also across two profiles, and the values with a reveal. Check: `go test -run 'TestDiffSecretChanges|TestDiffText|TestDiffReveal' ./internal/profilediff/`.

## 3. HTTP, docs and e2e

- [x] 3.1 The diff route with its action, the route test with `%2F`, the header flags and the description. Check: `go test -run 'TestEscapedSlashNames|TestRoutes|TestHeaderFlags' ./internal/api/profile/` and `go test -run TestAPIDescriptionDrift ./pkg/dustpan/`.
- [x] 3.2 The HTTP layer refuses a query with no `from` and bad values, and answers no secret value without `showSecrets`. Removal test: `TestDiffAnswers`. Check: `go test -run TestDiffAnswers ./internal/api/profile/`.
- [x] 3.3 `docs/reference/profiles-api.md` has the section "Diff". Check: `make docs-lint`.
- [x] 3.4 The e2e profiles step diffs two revisions and refuses a diff with no `from`. Check: Confirmed by: CI (`make e2e`).

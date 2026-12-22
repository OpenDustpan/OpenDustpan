## 1. Domain and glossary

- [x] 1.1 `CheckLabels` and `LabelChange.Check` refuse a bad key or value, a key twice, a set out of order, and more than 32 labels. Check: `go test -run 'TestMemoryStore/labels' ./pkg/profile/profiletest/`.
- [x] 1.2 `GLOSSARY.md`: the term "Label" covers a profile. Check: `make docs-lint`.

## 2. Store port

- [x] 2.1 `profiletest` cases for `Labels`, `SetLabels` and `LabelKeys`, before the adapters, with the memory store. Check: `go test -run TestMemoryStore ./pkg/profile/profiletest/`.
- [x] 2.2 The store refuses bad labels, another namespace than the fence, a stale `Before`, a stale fence and a bad audit entry (defense in depth under the service). Removal test: `testLabelInvalid`, `testLabelStale`, `testLabelFenced`. Denial entry test: the store writes no entry for a refused change (`testLabelFenced`); the service refusal of `profile:write` is a denial of the route, which the route wrapper audits (`TestRoutesEnforceDeclaredActions`). Check: `TestProfileConformance` on SQLite and PostgreSQL.
- [x] 2.3 SQLite and PostgreSQL: table `profile_labels`, queries through sqlc, `backup.Tables`, the portable spec and the backup round trip. Check: `go test -race -timeout 60m -run 'TestProfileConformance|TestBackupConformance' ./internal/store/sqlite/ ./internal/store/postgres/` and `go test -run 'TestRoundTripsOfBackup$' ./internal/servertest/`.

## 3. Service

- [x] 3.1 `UpdateLabels` refuses a bad key (also for a delete), a bad value, a long reason, a set above 32 and a caller with no `profile:write`, before the store. Removal test: `TestUpdateLabelsRefusals`. Denial entry test: `TestRoutesEnforceDeclaredActions` reads the denial of the route. Check: `go test -run TestUpdateLabels ./pkg/profile/profiletest/`.
- [x] 3.2 Each change writes an audit entry with each label before and after and sends `profile.label-changed`; a patch that changes nothing writes no entry; `LabelKeys` needs `profile:read`. Check: `go test -run TestUpdateLabelsLifecycle ./pkg/profile/profiletest/`.

## 4. HTTP, docs and e2e

- [x] 4.1 The label routes with their actions, the route test with `%2F` and the description. Check: `go test -run 'TestEscapedSlashNames|TestRoutes|TestHeaderFlags' ./internal/api/profile/` and `go test -run TestAPIDescriptionDrift ./pkg/dustpan/`.
- [x] 4.2 The HTTP layer refuses a body with no `labels` object and bad labels. Removal test: `TestLabelAnswers`. Check: `go test -run 'TestLabel' ./internal/api/profile/`.
- [x] 4.3 `docs/reference/profiles-api.md` has the section "Labels". Check: `make docs-lint`.
- [x] 4.4 The e2e profiles step labels a profile, reads the labels and the label keys, and deletes a label. Check: Confirmed by: CI (`make e2e`).

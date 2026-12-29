## 1. The identity

- [x] 1.1 Conformance tests of the two stores: one name in two namespaces, a name two times in one namespace, a hostile row for each part of the rule, and the order and the prefix of the list. Check: `TestPrincipalConformance` fails on main and passes after 1.3.
- [x] 1.2 `ValidateName`, `CheckNamespaceSubject` and the refusal of the prefix in `ValidateSubject` and at each sign-in. Guard tests: each letter case of the prefix. Check: `go test ./pkg/principal/...`.
- [x] 1.3 The column, the constraint and the index in both baselines, the queries and the adapters. Check: `sqlc diff` is clean and the suites pass on SQLite and PostgreSQL.
- [x] 1.4 The authorizer and the grant write fail for two rows of one subject. Check: a removal test with a store that gives two rows.
- [x] 1.5 The API answers `name`, with a hostile table for the create body, and the denial entry of a refused create. Check: `go test ./internal/api/server`.
- [x] 1.6 Two principals with one name, and a principal that is removed and made again: authorization, tokens, approvals and locks. Check: one named test for each guard.
- [ ] 1.7 An e2e step: two namespaces with `ci-deploy`. Check: `make e2e`. Confirmed by: CI.
- [x] 1.8 `docs/guides/principals-and-groups.md`, `docs/guides/workload-identity.md`, and `GLOSSARY.md` ("Principal of a namespace"). The API description does not hold the principal routes. Check: `make docs-lint` passes.

## 2. The audit log

- [x] 2.1 Conformance tests of the audit stores: the name and the namespace come from the row, an entry keeps them after a delete, and a changed column breaks the chain. Check: the audit suites fail on main and pass after 2.2.
- [x] 2.2 The columns, the hash, the append, the backup and the log sinks. Check: the suites pass on SQLite and PostgreSQL.
- [x] 2.3 `subjectName` and `subjectNamespace` in the audit routes and the export. Check: `go test ./internal/api/audit`.
- [x] 2.4 `docs/guides/audit-log.md`. Check: `make docs-lint` passes.

## 3. The entries about a principal

- [x] 3.1 The store adds `principalName` and `principalNamespace` to the entry of each successful change. Check: the case of `audittest` "an entry about a service principal of a namespace names it" fails on SQLite and PostgreSQL without the step. `TestTokenEntriesNameTheNamespacePrincipal`, `TestGrantEntryNamesTheNamespacePrincipal` and `TestEntryAboutNamespacePrincipalNamesIt` fail too.
- [x] 3.2 `docs/guides/audit-log.md`. Check: `make docs-lint` passes.

## 1. Domain and port

- [x] 1.1 Add the types, the checks and the port `AgreementStore` to `pkg/installation/agreement.go`. Check: `TestSigningKeyUseCheck`, `TestTokenUsePlan` and `TestAgreementHostile` in `pkg/installation/agreement_test.go`. Removal test of each guard: `TestAgreementHostile`. No denial entry at this layer: the service writes it (task 3.1).
- [x] 1.2 Add `MaxStaticTokens` and `Verifiers` to `pkg/identity/identity.go`. Check: `TestStaticTokensLimit` and `TestVerifiers` in `pkg/identity/statictokens_verifiers_test.go`. Removal test of the limit: `TestStaticTokensLimit`. No denial entry: the start fails before it opens the store.
- [x] 1.3 Add `HashWithSalt` to `pkg/localuser/argon2id/argon2id.go`. Check: `TestHashWithSalt` in `pkg/localuser/argon2id/hash_with_salt_test.go`.

## 2. Stores

- [x] 2.1 Write the conformance suite `RunAgreement` in `pkg/store/storetest/agreement.go`. Check: it runs from `internal/store/sqlite/agreement_test.go` and `internal/store/postgres/agreement_test.go`. Removal test of each store guard: the hostile cases and the case of two starts at the same time.
- [x] 2.2 Add the tables to `internal/store/sqlite/migrations/0168_baseline.sql` and `internal/store/postgres/migrations/0168_baseline.sql`, the queries to `internal/store/sqlite/queries.sql` and `internal/store/postgres/queries.sql`, and the adapters `internal/store/sqlite/agreement.go` and `internal/store/postgres/agreement.go`. Check: `RunAgreement` passes on both dialects, and `make generate` changes nothing.
- [x] 2.3 Add the tables to the control tables: `pkg/backup/backup.go`, `pkg/backup/coverage.go`, `internal/store/postgres/backup.go`, `internal/store/postgres/restore.go`, `internal/store/sqlite/backup_columns.go` and `internal/store/sqlite/restore.go`. Check: the coverage tests of both dialects pass, and a restore keeps the rows (`TestRestoreKeepsAgreement`).

## 3. Server

- [x] 3.1 Add the start step in `pkg/dustpan/agreement.go`, with `WithAgreementStore`. Check: the tests of the spec scenarios in `pkg/dustpan/agreement_test.go`. Removal test of the refusals: `TestStartRefusesUnknownSigningKey` and `TestStartRefusesMovedToken`. Denial entry: the same two tests read it.
- [x] 3.2 Add the routes in `internal/api/server/agreement.go`, the error codes in `internal/errcode/catalog_agreement.go`, and regenerate the API description. Check: `internal/api/server/agreement_test.go`. Removal test of the ID allowlist and of the authorization in the handler: `TestAgreementRoutesHostileID` and `TestAgreementHandlersAuthorize`. Denial entry: `TestAgreementHandlersAuthorize`.

## 4. User path

- [x] 4.1 Add the e2e step `TestBinaryAgreement` in `e2e/agreement_test.go`: the real binary refuses another key and another order, and it starts after the repair from the text of the error. Check: `E2E_SERVER=binary go test -tags e2e -run TestBinaryAgreement ./e2e/` passes.
- [x] 4.2 Write the order of a change in `docs/guides/several-instances.md` and `docs/guides/audit-log.md`, and the limit in `docs/reference/configuration.md`. Check: `make docs-lint` passes.
- [x] 4.3 Usability check: the operator repairs both refusals from the text of the error alone. Check: the e2e step reads the line from the error, and the pull request body records the walk.

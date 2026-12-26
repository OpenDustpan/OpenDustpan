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

## 5. Findings of the security review

- [x] 5.1 Compare all parts before the first write, in one port method `RecordStart`, as the last step of the start. Check: `RunAgreement` on both stores, `TestRefusedStartLeavesNoSigningKey` and `TestStartRefusedByAnotherStepLeavesNoRecord` in `pkg/dustpan/agreement_test.go`. Removal test of the order: the same tests.
- [x] 5.2 Refuse a start with a lost salt or with another salt or cost. Check: `TestStartUsePlanRefuses` and `TestStartRefusesLostSalt`. Removal test: the same tests. Denial entry: `TestStartRefusesLostSalt` reads it.
- [x] 5.3 Refuse to delete the key in use, and ask for a recent sign-in for both deletes. Check: `TestAgreementDeleteKeyInUse` and the rows of `freshAgreementRoutes`. Removal test: the same tests. Audit entry: `TestAgreementDeleteKeyInUse` reads it.
- [x] 5.4 Name the table and the ID of a damaged row, and prove the repair of the guide on both databases. Check: `TestAgreementRepair` in each store package, and `TestGuideHasTheRepairStatements` in `cmd/opendustpan`.
- [x] 5.5 Write a warning for an earlier token and for a refusal with no audit store, and limit the keys of the error. Check: `TestCheckAgreementWarnsOfOlderToken`, `TestRefusedStartWithoutAuditStoreWarns` and `TestUnknownKeysErrorLimit`.
- [x] 5.6 Prove the lock of PostgreSQL with a start that waits. Check: `TestAgreementLockOrdersSigningKeys` and `TestAgreementLockOrdersTokens`. Removal test: the same tests.

## 6. Findings of the second security review

- [x] 6.1 Compare before the first write of a start with `CompareStart`, and again in the last step. Check: `RunAgreement` on both stores, and `TestRefusedComparisonChangesNothing`, `TestStartRefusedByIssuerLeavesNoRecord` and `TestStartComparesTheSameTokensTwice` in `pkg/dustpan`. Removal test of both steps: the same tests. Denial entry: `TestRefusedComparisonChangesNothing` reads it.
- [x] 6.2 Load the TLS files before the start steps. Check and removal test: `TestRunWithBadCertificateChangesNothing`.
- [x] 6.3 Delete the salt before the tokens in the repair. Check and removal test: `TestAgreementRepair` in each store package runs a start between the statements, and `TestGuideHasTheRepairStatements` checks the order in the guide.
- [x] 6.4 Refuse a verifier whose hash is not the base64 text of 32 bytes. Check and removal test: `TestVerifierHashHostile` and the hostile cases of `RunAgreement`.
- [x] 6.5 Name the two key file settings in each text about a key that nobody must know again. Check: `TestAgreementDeleteKeyInUse`, and `TestBinaryAgreement` follows the steps of the guide with the real binary.

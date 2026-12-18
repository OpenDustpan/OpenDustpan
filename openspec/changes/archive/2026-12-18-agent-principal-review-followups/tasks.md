## 1. Agent list

- [x] 1.1 The agent list answers a ceiling grant only to a caller with the read action of the access of its object, and fails closed on an error of the authorizer. Check: `go test -run 'TestListAgentPrincipalsHidesCeilingGrantsWithoutReadAccess|TestAgentPrincipalsOfChecksTheReadOfEachCeilingGrant' ./internal/api/server/` passes and fails when the check is removed.
- [x] 1.2 The guide `docs/guides/dusty-principal.md` says which action each ceiling grant needs. Check: `make docs-lint` passes.

## 2. Store tests

- [x] 2.1 The two PostgreSQL tests of the agent checks use a fresh schema. Check: `go test -run 'TestCheckStagedAgentRecordsWithoutPrincipal$|TestConnectModelRefusesAZeroWrite' ./internal/store/postgres/` passes.
- [x] 2.2 Direct tests of `grantFences` and `checkEntryFences` in each dialect. Check: `go test -run 'TestGrantFences|TestCheckEntryFences' ./internal/store/sqlite/ ./internal/store/postgres/` passes and fails when a fence check is removed.

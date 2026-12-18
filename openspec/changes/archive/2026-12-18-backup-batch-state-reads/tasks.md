## 1. Tests first

- [x] 1.1 Add the conformance cases for `GetStateVersions`, `GetWorkspacesByID` and `GetKeys`. Check: `go test ./internal/store/sqlite ./internal/store/postgres -run 'TestWorkspaceConformance|TestSecretsConformance'`.
- [x] 1.2 Add the page tests of the key page, the state blob page and the backup copy loop, with a hostile case for each layer. Check: `go test ./pkg/secret ./pkg/workspace ./pkg/backup -run 'KeyPage|StateBlobPage|PreparesSealedBlobsInPages'`.

## 2. Definition of done

- [x] 2.1 Add the three batch reads to the ports and both SQL adapters, the page to the workspace service and the secret service, and the page loop to the backup copy loop; remove the allowance from the growth rule. Check: `go test ./internal/servertest -run TestRoundTripsOfBackup` passes with PostgreSQL.

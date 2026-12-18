## 1. Tests

- [x] 1.1 Add the cases `testKeyRename` and `testKeyRecreate` and the harness functions `Rename` and `Purge` in `pkg/registry/registrytest/keystore.go`. Check: `go test -race -run 'TestRegistryKeyConformance' ./internal/store/sqlite/ ./internal/store/postgres/` passes.
- [x] 1.2 Implement `Rename` and `Purge` in `internal/store/sqlite/registry_test.go` and `internal/store/postgres/registry_test.go`. Check: the two cases run and pass in both dialects.

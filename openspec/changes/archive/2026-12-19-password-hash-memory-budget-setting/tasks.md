## 1. The setting

- [x] 1.1 Declare `--password-hash-memory-budget-kib` with its variable and file key, and regenerate the configuration reference. Test: `go test ./internal/cli/ -run TestConfigurationReference`.
- [x] 1.2 Refuse a value out of range at the start of `serve`, and give `dev` the default. Test: `go test ./cmd/opendustpan/ -run 'TestServeChecksThePasswordHashBudget|TestDev'`.
- [x] 1.3 Add `dustpan.WithPasswordHashMemoryBudget` and use it for the hash budget. Test: `go test ./pkg/dustpan/ -run TestPasswordHashBudgetReachesTheService`.
- [x] 1.4 Check the value in the settings resource in the e2e suite. Test: `go vet -tags e2e ./e2e/`.

## 2. Document

- [x] 2.1 Describe the setting in the local users guide.

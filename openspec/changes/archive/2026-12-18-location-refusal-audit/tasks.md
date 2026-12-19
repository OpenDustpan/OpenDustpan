## 1. Failing tests

- [x] 1.1 The location tests of the jobs API (`TestStartRefusesRepositoryCredentials`, `TestStartRefusesRepositoryAddressHost`) require one denied entry with the fixed reason and no repository.
- [x] 1.2 The location tests of the drift API (`TestStartCheckRefusesRepositoryCredentials`, `TestStartCheckRefusesRepositoryAddressHost`) require the same entry.

## 2. Implementation

- [x] 2.1 `checkLocation` in `internal/api/jobs/start.go` writes the denial entry.
- [x] 2.2 `checkLocation` in `internal/api/drift/start.go` writes the denial entry.
- [x] 2.3 `docs/reference/jobs-api.md` and `docs/reference/drift-api.md` state the entry.

## 3. Check

- [x] 3.1 A removal of each `guard.Record` call and of each repository check fails the tests of 1.1 and 1.2.
- [x] 3.2 `make test-changed` passes.

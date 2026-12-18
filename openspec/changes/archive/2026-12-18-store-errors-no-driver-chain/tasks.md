## 1. Keep the driver error out of the chain

- [x] 1.1 Add `storeerr.Step` with a unit test (`TestStepKeepsTheDriverOutOfTheChain`).
- [x] 1.2 Use it for the quota inserts and for the failed queries of `unmanaged_scans.go` in both dialects. Removal test: `TestQuotaInsertFailuresKeepTheDriverOutOfTheChain` and `TestUnmanagedInsertFailuresKeepTheDriverOutOfTheChain` fail on SQLite and on PostgreSQL.
- [x] 1.3 Add the self-service case "a reservation key that no check covers is ErrInvalid and stores nothing". Removal test: the case fails when the guard of the memory double is removed.

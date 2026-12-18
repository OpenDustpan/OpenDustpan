## 1. Bind the declare to the held lock

- [x] 1.1 The handler passes `Authority.HeldLockID`. Check: `TestCreateStateVersionTellsTheDomainWhenGatesWereSkipped`.
- [x] 1.2 The service refuses a declare whose held lock is gone, of another principal or new. Removal test: `TestDeclareRefusedWhenTheLockChangedAfterTheGateDecision` (fails with the guard removed). Denial entry test: `TestCreateStateVersionTellsTheDomainWhenGatesWereSkipped`.
- [x] 1.3 The SQLite and PostgreSQL stores check the lock that the version names in the declare transaction. Removal test: `testCreateStateVersionLockChanged` of the store conformance suite (fails on each dialect with the guard removed). Denial entry test: as in 1.2.
- [x] 1.4 The handler writes the denied audit entry of a lost lock. Removal test: `TestCreateStateVersionTellsTheDomainWhenGatesWereSkipped` (fails with the record call removed).

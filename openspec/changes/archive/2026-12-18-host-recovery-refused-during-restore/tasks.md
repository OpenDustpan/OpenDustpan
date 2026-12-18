## 1. Refuse a host recovery during a restore

- [x] 1.1 Add `ListRunningRestoreIDs` to the queries of each dialect and `HostStore.RunningRestores` to each store, with the conformance cases "a host recovery while a restore checks changes nothing" and "a host recovery while a restore applies changes nothing" in `pkg/accesstoken/accesstokentest`.
- [x] 1.2 Refuse `CreateHostRecovery` in its transaction with `accesstoken.ErrRestoreRunning` in each store. Removal test: the two conformance cases fail on SQLite and on PostgreSQL.
- [x] 1.3 Refuse `HostIssuer.Recover` before the recovery, and fail closed on a read error. Removal test: `TestHostIssuerRefusesDuringRestore`.
- [x] 1.4 Refuse in the host command before the sweep, with the step that helps, and fail closed on a read error. Removal test: `TestHostRefusesDuringRestore`.
- [x] 1.5 Document the refusal and the effect of a restore on a temporary administrator in `docs/guides/host-recovery.md`. Check: `make docs-lint`.

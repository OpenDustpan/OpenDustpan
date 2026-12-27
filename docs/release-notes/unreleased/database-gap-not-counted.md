### A database gap no longer ends background operations

- When the server cannot reach the database, a backup, a restore, a store check
  or another background operation waits and runs again. The gap does not count
  as a failed attempt or as a crash. `docs/reference/code-rules.md` lists the
  exceptions, for example the sweeps that go on at their next tick.
- A step that returns only after its claim ended, 20 times with no recorded step
  between them, ends its operation failed. The answers of a backup and of its
  check have the new field `livingExpiryCount`.
- A failed restore can have three new error codes: `restore.stuck-step`,
  `restore.data-not-checked` and `restore.data-live`.
- The schema has a new table and a new column. A `dev` database of an earlier
  build does not open.
- What to do: run `opendustpan dev reset` for a `dev` database.

### Go SDK: changes for a store outside this repository

- `durable.Store` has the new methods `RecheckExpiries` and `FailStuck`.
- `backup.RestoreEnd` has the new field `Audit`. The store writes these entries
  in the transaction of the end.
- `GetBackupStatus` returns `durable.ExpiryCounts` in place of a number.
- `TryLockSweep` of `inventory.SweepLocker` also returns a function that checks
  the lock.
- `durable.KindSpec` has the new field `EndStuck`. `durable.NewRunner` refuses an
  empty owner.
- `dustpan.WithInstanceID` now also names the process in the claims of its
  operations and in its heartbeat. Give each start a new random ID, or leave the
  option out.
- What to do: change your store and your calls, then run the conformance suites
  `pkg/durable/durabletest` and `pkg/store/storetest`.

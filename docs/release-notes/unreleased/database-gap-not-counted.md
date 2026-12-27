### A database gap and the durable operations of the Go SDK

- A gap in the database no longer ends a backup, a restore, a store check or a
  scheduled job as failed.
- The schema has a new table and a new column. A `dev` database of an earlier
  build does not open.
- In the Go SDK, a store outside this repository must follow these changes:
  - `durable.Store` has the new methods `RecheckExpiries` and `FailStuck`.
  - `backup.RestoreEnd` has the new field `Audit`. The store writes these entries
    in the transaction of the end.
  - `GetBackupStatus` returns `durable.ExpiryCounts` in place of a number.
  - `TryLockSweep` of `inventory.SweepLocker` also returns a function that checks
    the lock.
- What to do: run `opendustpan dev reset` for a `dev` database. For a store of
  your own, add the methods and run the conformance suites
  `pkg/durable/durabletest` and `pkg/store/storetest`.

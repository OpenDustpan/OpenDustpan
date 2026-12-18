## 1. SQLite guard files

- [x] 1.1 Remove the guard file of a staged file or a snapshot in `removeSnapshot` and `removeSnapshotErr` when no store holds it, and never open or remove a name that is not a regular file. Removal tests: `TestRemoveSnapshotRemovesAFreeGuard` (a released guard, a held guard, a planted link).
- [x] 1.2 Remove the guard file of the work file after the rename in `swapStaged`. Removal test: `TestRestoreLeavesNoStagingFiles/applied`; the check-only path: `TestRestoreLeavesNoStagingFiles/check_only`.

## 2. fs blob store directories

- [x] 2.1 Remove the empty parent directories of a deleted key, never the root or the temporary directory. Removal test: `TestDeleteRemovesEmptyDirectories`.
- [x] 2.2 Make the directory again and link again in `Put` when a delete removed the directory in between. Removal test: `TestPutDuringDeleteOfItsDirectory`.

## 3. Docs

- [x] 3.1 Say in `docs/guides/backup-restore-upgrade.md` that `backup check` needs the record of the backup, and that a copied backup is checked with `restore --check-only`. Check: `make docs-lint`.

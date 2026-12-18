## 1. Chain helpers

- [x] 1.1 Add `audit.RestoredChainRecord` and `ChainWalk.FinishRestored`, with unit tests and a hostile table for the record.

## 2. Staged checks

- [x] 2.1 Walk the staged audit chain in the SQLite restore check, with a hostile table and a restore-level test.
- [x] 2.2 Walk the staged audit chain in the PostgreSQL restore check, with a hostile table and a restore-level test.

## 3. Docs

- [x] 3.1 Say in `docs/guides/backup-restore-upgrade.md` that a restore refuses a backup whose audit chain does not match.

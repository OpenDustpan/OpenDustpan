Issue: #2199.

## Why

**Persona: operator.** An operator runs a scheduled restore test on a SQLite
server with the fs blob store, as `docs/guides/backup-restore-upgrade.md`
says. The guide says "The last steps of a restore drop its staging areas."
After each restore one more file and one more directory tree stay:

1. A 0-byte `<database>.stage-rst-<id>-<token>-lock` file next to the
   database, for each restore. The staged database file itself is gone.
2. An empty `restore-tmp/<restore id>/...` directory tree in the blob
   directory. The temporary blob keys are gone, but their directories stay.
3. On a new machine, `opendustpan backup check --backup <id>` answers
   `404 Not Found: backup not found` for a backup that
   `opendustpan restore --backup <id> --check-only` accepts.

## What Changes

- SQLite: the cleanup of a staged file or a snapshot removes its guard file
  (`<file>-lock`) too, when no store holds its lock. The swap removes the
  guard file of the staged file after the rename moves that file to the live
  path. A guard that a store holds stays, and a name that is not a regular
  file is never opened or removed.
- fs blob store: `Delete` removes each parent directory of the key that it
  leaves empty, up to the root. It never removes the root or the temporary
  directory. `Put` makes its directory again and tries the link again when a
  `Delete` removed the directory in between, at most 32 times.
- Docs: `backup check` reads the record of the backup in the database. On a
  new machine, the guide now says to check a copied backup with
  `opendustpan restore --backup <id> --check-only`.

## Evidence

- `removeSnapshot` and `removeSnapshotErr` (`internal/store/sqlite/backup.go`
  on main) remove the file, `-wal`, `-shm` and `-journal`, not the guard
  file that `acquireGuard` makes (`processguard.go`, `guardSuffix = "-lock"`).
  `release` keeps the guard file on disk on purpose, for the next store of
  the same path.
- `swapStaged` (`internal/store/sqlite/restore.go`) renames the work file to
  the live path; nothing removes the guard file of the old name.
- `(*fs.Store).Delete` (`pkg/blob/fs/fs.go` on main) removes the file only.
- The check handler (`internal/api/server/backups.go`, `checkBackup`) answers
  404 for an ID with no backup row, on purpose: "callers can tell unknown
  from corrupt". The change keeps that answer and documents the path that
  works.

## Decisions

- A guard file that a store holds stays. Removing it while a store holds the
  lock would let a second store take a new lock on a new file at the same
  name. The cleanup takes the lock first, removes the file, then releases it.
- The prune of empty directories is in the fs store for every key, not only
  for the keys of a restore: an empty directory holds no object, and a list
  of a prefix with no directory answers an empty page already.
- `backup check` keeps its 404 for a backup with no record. A change of the
  check to read the target alone would change an API answer that callers use
  to tell unknown from corrupt. `restore --check-only` already runs the same
  checks on the target and changes no data.

## ADR check

- ADR 38 decision 3 ("a load into a staging area (a separate SQLite file,
  or a separate PostgreSQL schema)") and decision 6 (apply): not
  owner-tagged. The change removes leftovers after the steps; it does not
  change a step. Changed by ADR 42, 48, 70, 151, 210, 212, 248.
  `rg -n "guard file|restore-tmp|backup check" docs/adr/0038* docs/adr/0042*
  docs/adr/0048* docs/adr/0070* docs/adr/0151* docs/adr/0210* docs/adr/0212*
  docs/adr/0248*` finds only ADR 151, lines 168, 307, 348-368, 512 and 576.
  Those lines give the rules of `backup check` for the gaps of redactions and
  for object versioning. None says how the check finds a backup, and the
  change does not change those rules.
- ADR 39 decision 1 (commands never touch the database): the check stays on
  the server. No command reads the target.

## Open questions

none

Considered: remove a held guard file (answered: no, it stays); prune
only the restore keys (answered: every key, an empty directory holds no
object); change `backup check` to read the target alone (answered: no, the
404 stays and the guide names `restore --check-only`).

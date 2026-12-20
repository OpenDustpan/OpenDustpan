---
version: 1
---

Issue: #5227 (first part).

## Why

**Persona: operator.** The SQLite store checks each database file (mode, hard-link count, regular file) by its path (`Lstat`), before and after the connect and for each new connection. A process that can write to the directory can put another file at the path between the check and the open. The open then uses a file that the check did not see. The rollback journal (`-journal`) has no path check at all.

## What Changes

- A private SQLite VFS (`privateVFS`) opens each named file of a database through the file VFS of the driver, and then checks the file that it opened by its descriptor (`fstat`), with the rules of the path checks: a regular file, one hard link, and a mode that only the owner can access. A wide mode passes only when the operator allowed it. A refused file is closed and the open fails with `ErrFileMode`, before SQLite reads it.
- The VFS returns the file of the driver unchanged, so every optional file interface of the driver stays. The driver's own `Delete`, `Access` and `FullPathname` answer, so their SQLite codes stay.
- `openPrivate` and `openGuardedFile` add the VFS parameter to the DSN. A DSN that selects another VFS is refused, so no caller can skip the check.
- The path checks and the check of the open file share one rule function (`checkFileInfo`).
- The two `VACUUM INTO` targets (the backup snapshot and the work copy of a restore) get a URI with `modeof`. Without it, SQLite made the work copy and the rollback journal of each copy with the default mode of the process, often 0644, until a later step set 0600. The check of the open file found this, and it refuses such a file.
- `.golangci.yml`: `ireturn` allows `github.com/ncruces/go-sqlite3/vfs.File`, because the VFS interface of the driver requires that return type. It follows the entries for the pgx interfaces. ADR 7 says that a rule that is noise changes in the configuration with a reason, not with suppressions.

The issue asks for a wrapper that forwards each optional file interface. The VFS returns the file of the driver itself, so it forwards nothing and cannot drop an interface. Some interfaces of the driver are unexported, so a wrapper could not forward them.

The issue names an owner check. The path checks have no owner check today, and an owner rule can refuse a working installation (for example a volume that another user ID owns). This change keeps the rules of the path checks and adds no owner rule.

Out of scope: the `-shm` file. The shared-memory code of the driver opens it, not the VFS. The path checks cover it, and the directory permissions are the layer that stops a swap of it.

Upgrade path: none. A file that the path checks accept, the check of the open file accepts too. A rollback journal that SQLite makes with a wide mode is refused. The store DSNs set `modeof`, so SQLite makes the journal with the mode of the database file.

## ADR check

ADR 415 (the ncruces driver) stays: the VFS is an interface of that driver. ADR 250 (defense in depth): the check of the open file is a new layer, and the path checks stay. ADR 7: the `ireturn` entry is a configuration change with a reason.

## Open questions

none

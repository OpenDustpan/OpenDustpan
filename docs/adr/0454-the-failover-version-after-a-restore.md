# 454. A restore gives a failover version above each version in use

Status: accepted · 2026-12-22. The lead decided it. The project owner has yet to confirm it.

Changes:

- Changes ADR 38 decision 7: the failover version after a restore.
- Changes ADR 248 decision 6: a restore can raise the failover version by more than one.

## Context

ADR 248 decision 6 says that the failover version goes up by one at each
promotion and at each restore. A restore added one to the version in the
backup. But the live version can already be that number. For example, the live
version is 2, and the backup holds version 1. After the restore, the version is
2 again. The store then accepts a write that read the version before the
restore, and the write lands in the restored data.

This state occurs after a second restore of the same backup, and after an undo
of a restore.

## Decision

1. **The version after a restore (lead, 2026-12-22, owner to confirm).** A
   restore gives each restored namespace this failover version: the maximum of
   its version in the backup and the highest version of all live namespaces,
   plus one. The server reads the live versions in the transaction of the
   swap. No write can change them between the read and the end of the swap.
2. **All live namespaces count (lead, 2026-12-22, owner to confirm).** A
   restore can remove a live namespace that the backup does not hold. A later
   restore can bring it back. Its own live row is gone then, so a maximum for
   each name is not sufficient.
3. **A promotion does not change.** The version still goes up by one at each
   promotion.

## Cases that stay open

An earlier number can come back in these cases, because no live row holds the
highest number that was used:

- No namespace is live when the restore starts. For example, a restore of a
  backup with no namespace came before it. Each namespace then gets its own
  version in the backup plus one. Only a process from before the previous restore can
  still hold an old fence there, because no client can read a fence while no
  namespace is live.
- A restore removes a namespace, and a user then makes a new namespace with
  the same name. The new namespace starts at version 1. The fence holds the
  name of the namespace and not its ID. A test on SQLite and PostgreSQL showed
  that the store accepts a write with the old fence. The planned ADR 446
  reserves the name of a namespace that a restore removed. This case ends when
  the server reserves those names. The server does not do this yet.

The fix for both cases is a stored highest version, or the namespace ID in the
fence. Each one changes the schema or the shared fence type, so this decision
does not include it.

## Consequences

- The number is not a count of the failovers and the restores. It only tells
  whether a write is from before a change.
- After a restore, a namespace can skip numbers. No code may expect the next
  number.
- The swap on PostgreSQL waits for a write in progress that changes a row of
  the namespaces table.

# 454. A restore gives a failover version above each version in use

Status: accepted · 2026-12-31. The project owner decided it.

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

A live row alone cannot hold the highest number. A restore can remove a
namespace, and a user can make a new one with the same name. The fence holds
the name of the namespace and not its ID.

## Decision

1. **The version after a restore (owner, 2026-12-31).** The swap transaction
   gives every restored namespace one more than the maximum of the
   installation floor, the live namespace versions and the incoming namespace
   versions. A write that read a version before the restore cannot commit
   into the restored data, and a namespace that is made later never starts
   below the floor.
2. **The installation stores the number (owner, 2026-12-31).** The row of the
   installation holds the highest failover version that a restore gave. Each
   restore takes the maximum of this floor, the live versions and the versions
   in the backup, and adds one. It does so also when the backup holds no
   namespace. The server reads and writes the floor in the transaction of the
   swap. The floor stays local and only rises: a restore keeps the row of the
   installation, repeats and undos keep it or raise it, namespace creation
   does not change it, and the floor in a backup of another installation does
   not count.
3. **A new namespace.** The store refuses a new namespace with a version below
   the stored number, in the statement that makes it. The service then tries
   again with that number. An installation that never restored still gives
   version 1.
4. **A limit for the versions in a backup.** A restore refuses a backup with a
   version below 1, or above both 2^40 and the highest version that the
   installation used. It refuses before the swap, and the error names the
   version. At one restore each second, 2^40 takes more than 30000 years. One
   version near the end of the 64-bit range would make each later restore fail.
5. **A promotion does not change.** The version still goes up by one at each
   promotion.

The version in the backup must count. After the loss of a database it is the
only known version. Most installations never restored, so nearly every old
process holds version 1. A restore of a backup at version 1 gives version 2.

## Cases that stay open

- The database itself is lost, and a restore goes into an empty database. The
  versions that were used after the backup are then not known, so the operator
  must stop every old server and runner before the restore. When an old server
  cannot be stopped, give the new database another address or other
  credentials, so that the old server cannot connect to it.
- A forged backup can hold a version of exactly 2^40. The installation that
  restored it can restore its own backups, but a fresh installation refuses
  them. The authentication of a backup is a separate subject (issue 5708).

## Consequences

- The number is not a count of the failovers and the restores. It only tells
  whether a write is from before a change.
- After a restore, all namespaces have the same version, and a namespace can
  skip numbers. No code may expect the next number.
- A row in a backup that stores a failover version, to compare it later, stays
  below the new version when it is not above the version of its namespace.
- The swap on PostgreSQL waits for a write in progress that changes a row of
  the namespaces table.

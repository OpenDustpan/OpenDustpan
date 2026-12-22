# 460. The blob list of a backup is in parts, and a backup reads what it writes

Status: accepted · 2026-12-22. Records a decision of the project owner of 22 December 2026, and decisions of the lead. The owner knew five facts. They are parts of 10,000 entries, the limit of 10 million blobs, and the SHA-256 of each blob. They are also that a backup of the old format does not restore, and 3 to 5 GB of memory near the limit (an estimate)

Changes:

- Changes ADR 30 decision 6: the manifest names the parts of the blob list, and not each blob.
- Changes ADR 42 decision 4: the manifest format number goes to 4.
- Changes ADR 253 decision 2: the manifest format number goes from 3 to 4.
- Changes ADR 212 decision 5: the start of a restore is two entries, and the second one names the SHA-256 of the manifest.

## Context

The manifest of a backup has one entry for each blob of the installation. The
writer sets no limit on it. The reader refuses a manifest above 64 MiB. The
finish step of a backup reads its own manifest with that reader.

So an installation with many blobs can make no backup. A run on main at
`5f6b255ce` shows it: a backup of 450,000 item keys copies each blob, and then
fails with "manifest of backup bkp-many is larger than 67108864 bytes". A
restore makes a backup of the live data first, so it stops too.

A higher limit moves the problem, because the reader holds the whole manifest
in memory.

Two other facts are important for the format. A backup has no authentication,
and the project owner has the question about it (issue #5708). No tag shipped a
backup format, so a change needs no code for an earlier one (ADR 72).

The lead told the project owner five facts on 22 December 2026, and the owner
answered:

```text
"the backup change is approved"
```

The five facts have the tag "(owner, 2026-12-22)" below:

- The lists of a backup are in parts of 10,000 entries.
- A backup has at most 10 million blobs.
- Each blob has a SHA-256.
- A backup of the old format does not restore.
- A backup near the limit needs an estimated 3 to 5 GB of memory.

The lead decided the rest. It has the tag "(lead, 2026-12-22)". The
authentication of a backup (issue #5708) is not a part of this answer and stays
open.

## Decision

1. **Lists in parts (owner, 2026-12-22).** The blobs, the damaged blobs and the registry files of a
   backup are three lists. Each list is in parts of 10,000 entries, and the last
   part can have fewer. The form of a part (lead, 2026-12-22): a part is one object in the directory of the attempt.
   The manifest names each part with its number of entries, its size and its
   SHA-256, in order. The manifest names no key of a part object. The reader
   makes the key from the list and the position.
2. **Each blob entry has the SHA-256 of the stored bytes (owner, 2026-12-22).** The entry on main
   has the size and the MD5 only. Two contents can have one MD5, so these two
   values do not name the bytes. The backup computes the SHA-256 when it copies
   a blob. The check and the restore compare the size, the MD5 and the SHA-256.
3. **A changed part stops the restore before the swap (lead, 2026-12-22).** The reader reads one
   part into memory, compares its size and its SHA-256 with the manifest, and
   only then decodes it. A missing part, two parts in each other's place, a cut
   part or a changed part is `ErrCorrupt`. One function reads and checks all
   parts of the three lists, with the rules between the lists. The end step of a
   backup, the check of a backup, and the stage step of a restore call it.
4. **A backup reads what it writes (lead, 2026-12-22).** The writer decodes each part and the
   manifest with the function of the reader before it stores them. The writer
   and the reader get their limits from one value. So a backup cannot store a
   list that its reader refuses.
5. **Each list has a limit.** The limit of 10 million blobs is a decision of the
   owner (owner, 2026-12-22). The other limits and the warning are decisions of
   the lead (lead, 2026-12-22).

   | List | Limit |
   | --- | --- |
   | Entries of each of the three lists | 10 million, in 1,000 parts |
   | Size of a part | 8 MiB |
   | Key IDs, and primary installations | 1,000 each, 256 bytes for each |
   | Blobs with no size and MD5 (`unverified`) | 10,000, as now. The reader refuses more too |
   | Table files and row counts | one for each table of the server |
   | Size of the manifest | 16 MiB |

   A backup above a limit fails before it copies the first blob. The snapshot
   stops at the limit, before the list in memory grows above it. The error names
   the list and the limit. The guide gives the limit of 10 million blobs.

   The server warns before the limit. From 80 percent of a limit on, so from 8
   million blobs on, each backup succeeds with a warning that has the list, the
   number and the limit. The API and the CLI show it, the server log has one line
   for the backup, and a metric gives the number and the limit.
6. **The place of an authentication (lead, 2026-12-22).** An authentication of a backup covers the
   exact bytes of `manifest.json`. The manifest holds the SHA-256 of each table
   file and of each part, and each blob entry in a part holds the SHA-256 of its
   blob. So this covers all bytes of the backup. The authentication is in an
   object of its own next to the manifest. So it does not change the manifest or
   its format number, and a new key can make a new authentication with no new
   backup. This ADR adds no authentication. The project owner decides that in
   issue #5708.
7. **One form of the bytes (lead, 2026-12-22).** The reader encodes the decoded manifest again and
   refuses bytes that differ. It does the same for each part. So a member that
   it does not know, a member that is there two times and other white space are
   refused. The digest that a restore pins is the SHA-256 of the exact bytes of
   `manifest.json`. The start of a restore is two audit entries. The first
   one records the accepted request, with no SHA-256, because the restore did not
   pin a manifest yet. The stage step writes the second one into the live log
   right after it pins the manifest, with the SHA-256. The end entry and the
   failure entry name it too. A failure entry of a restore that could read no
   manifest says so.
8. **The API does not send the three lists (lead, 2026-12-22).** Each answer with
   a manifest has six numbers, also when they are 0: `blobCount`, `blobBytes`,
   `damagedCount`, `registryFileCount`, `registryFileBytes` and
   `unverifiedCount`. The entries of the three lists are in the target. The
   answer of a backup loses `unverifiedKeyCount`, so that the number has one
   place. A backup with no manifest has no `manifest` in its answer.
9. **A backup of the old format does not restore (owner, 2026-12-22).** The
   manifest format goes from 3 to 4, and no code converts a backup of format 3.

## Alternatives

- **A higher limit.** The problem comes back later, and each reader needs more
  memory.
- **One list object, read as a stream.** The reader knows the SHA-256 only at
  the end, after it used the entries. A part of a fixed size lets it compare the SHA-256 first.
- **No list.** The restored rows name each blob too. But then the check of a
  backup needs a database, and nothing says which size and MD5 the sealed bytes
  in the target have.
- **A field for the authentication in the manifest.** The bytes that it covers
  must then leave the field out, so writer and reader need one common form of the
  JSON. An object of its own covers the bytes as they are.
- **Compressed parts.** They are smaller. But the reader then needs a second
  limit, for the size after the decompression. The parts have about 23 MB for
  100,000 item keys, by calculation. This ADR takes the simple form.
- **A limit of 10 on the damaged blobs.** A restore refuses more missing live
  blobs than that. But it reads the number and the first keys from the backup
  that it made before. With the limit, that backup fails, and the operator loses
  the text that names them.

## Consequences

- An installation with more than 10 million blobs can make no backup. A higher
  limit needs a writer that does not hold the references of all blobs.
- The manifest and one part are in memory at a time. The writer and the check of
  the staged data still hold one list of the references of all blobs, as now.
  Measured with a small program for 1 million references with a key of 80 bytes:
  134 MB as on main, and 164 MB with the SHA-256. The program had 432 MB of heap
  from the system, because the list grows by copies. By calculation, one list
  of 10 million blobs needs about 1.6 GB, and 3 to 5 GB at its peak. The owner
  knows this estimate (owner, 2026-12-22). The list of
  the damaged blobs adds to it. So a server with 4 GB of memory can stop below
  the limit. The guide says this.
- A backup of format 3 does not restore on a server with this change. No tag
  shipped format 3. An operator who tests main makes a new backup.
- A backup makes one more write to the target for each 10,000 blobs. Each of
  these writes reads the claim one time, as each write under `backups/` does.
- The server reads the parts again in the stage, check, copy and end steps of a
  restore. It reads the objects of all blobs in some of these steps already, so
  this adds one read for each 10,000 blobs.
- A part that changes after the check stops the copy. The blobs of the parts
  before it can then be in the live store. Their bytes are the bytes that the
  check accepted.
- A failed or canceled backup leaves its parts in the target, as it leaves its
  table files on main (issue #5853).
- The console reads the number and the bytes of the blobs from `manifest.blobs`
  and shows an error without that list. It must accept the two forms before a
  server without the list goes out. Its change (console #323) merges first.

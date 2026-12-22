# 460. The blob list of a backup is in parts, and a backup reads what it writes

Status: accepted · 2026-12-22. Records decisions of the lead of 22 December 2026. The project owner did not accept them yet

Changes:

- Changes ADR 30 decision 6: the manifest names the parts of the blob list, and not each blob.
- Changes ADR 42 decision 4: the manifest format number goes to 4.
- Changes ADR 253 decision 2: the manifest format number goes from 3 to 4.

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

## Decision

1. **Lists in parts (lead, 2026-12-22).** The blobs, the
   damaged blobs and the registry files of a backup are three lists. Each list
   is in parts of 10,000
   entries, and the last part can have fewer. A part is one object in the
   directory of the attempt. The manifest names each part with its number of
   entries, its size and its SHA-256, in order. The manifest names no key of a
   part object. The reader makes the key from the list and the position.
2. **A changed part stops the restore before the swap (lead, 2026-12-22).** The reader reads one part into memory, compares its size and its
   SHA-256 with the manifest, and only then decodes it. A missing part, two parts
   in each other's place, a cut part or a changed part is `ErrCorrupt`. The keys
   go up in the whole list, also from one part to the next, so no key is in the
   list two times.
3. **A backup reads what it writes (lead, 2026-12-22).** The
   writer decodes each part and the manifest with the function of the reader
   before it stores them. The writer has no limit of its own. A test limit
   reaches the writer and the reader through one value. So a backup cannot store
   a list that its reader refuses.
4. **Each list has a limit (lead, 2026-12-22).** The numbers
   are a proposal of this ADR:

   | List | Limit |
   | --- | --- |
   | Parts of each of the three lists | 10,000, so 100 million entries |
   | Size of a part | 8 MiB |
   | Key IDs, and primary installations | 1,000 each, 256 bytes for each |
   | Blobs with no size and MD5 (`unverified`) | 10,000, as now. The reader refuses more too |
   | Table files and row counts | one for each table of the server |
   | Size of the manifest | 16 MiB |

   A backup above a limit fails before it copies the first blob. The error names
   the list, the number and the limit.
5. **The place of an authentication (lead, 2026-12-22).** An
   authentication of a backup covers the exact bytes of `manifest.json`. The
   manifest holds the SHA-256 of each other part of the backup, so this is
   sufficient. It is in an object of its own next to the manifest. So a later
   authentication does not change the manifest or its format number, and a new
   key can make a new authentication with no new backup. This ADR adds no
   authentication. The project owner decides that in issue #5708.
6. **The restore pins the exact bytes.** The digest that a restore pins is
   the SHA-256 of the bytes of `manifest.json`. An
   operator can compute the same value with `sha256sum`. The reader refuses a
   member that it does not know.
7. **The API does not send the list.** The answers with a manifest give the
   number of blobs and their bytes, and the number and the bytes of the registry
   files. They do not give the entries. The entries are in the target.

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
  limit, for the size after the decompression. The parts have about 15 MB for
  100,000 item keys. This ADR takes the simple form.
- **A limit of 10 on the damaged blobs.** A restore refuses more missing live
  blobs than that. But it reads the number and the first keys from the backup
  that it made before. With the limit, that backup fails, and the operator loses
  the text that names them.

## Consequences

- The number of blobs does not stop a backup below 100 million.
- A backup of format 3 does not restore on a server with this change. No tag
  shipped format 3. An operator who tests main makes a new backup.
- The manifest and one part are in memory at a time. The writer and the check of
  the staged data still hold one list of the references of all blobs, as now.
  This list is about 130 bytes for each blob, by calculation. Issue #5777 does
  not remove it.
- A backup makes one more write to the target for each 10,000 blobs. Each of
  these writes reads the claim one time, as each write under `backups/` does.
- The server reads the parts again in the stage, check, copy and end steps of a
  restore. It reads the objects of all blobs in some of these steps already, so
  this adds one read for each 10,000 blobs.
- The console must not read `manifest.blobs`. The console repository needs a
  change before a console with that field meets this server.

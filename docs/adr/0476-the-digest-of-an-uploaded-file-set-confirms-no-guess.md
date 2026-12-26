# 476. The digest of an uploaded file set confirms no guess

Status: accepted · 2026-12-26. Decision of the lead. The owner accepted the file set and the Linux runners of ADR 199, and gets this decision by name

Changes:

- Extends ADR 199 decision 2: the manifest of an upload holds a random value, so its digest has one too.
- Changes ADR 199 decision 3: the same content gives the same bytes only for a file set that the server renders.

## Context

The digest of a file set is the SHA-256 of its manifest (ADR 199 decision 2).
The manifest holds the path, the mode, the size and the SHA-256 of each file.
The server seals the manifest, but the digest stays in plain text: in the record
of the file set, in the configuration version, in the job, in audit entries and
in each backup.

An upload from a laptop can hold a secret, for example a password in a
`.tfvars` file. A person who has a copy of the database, and who knows the other
files, can build the manifest for each candidate password and compare the
digest. A match confirms the password. RFC 74 section 7 names this cost for a
person who can read the manifest. The digest alone is enough. The review of
issue #4117 showed this with the real converter on 26 December 2026.

No route stores an upload yet.

## Decision

1. **The manifest of an upload holds a random value (lead, 2026-12-26).** The
   value has 32 bytes from the random source of the operating system. The server
   makes it for each upload. So the digest of an upload confirms no guess to a
   person who cannot open the manifest.
2. **The value is only in the sealed manifest (lead, 2026-12-26).** It is in no
   API answer, log, audit entry, error or column. The launcher gets it as a part
   of the manifest, because it compares the manifest with the digest.
3. **The producer decides whether the value must be there (lead, 2026-12-26).**
   The format has a list of the producers. A producer of uploads needs the value.
   A producer of the server must not have it. The writer and the launcher each
   refuse a file set that breaks this rule, and a producer that is not on the
   list.
4. **A repeated upload finds its first result (lead, 2026-12-26).** The server
   compares the bytes with the MAC of the first upload before it makes a file set.
   It never compares digests of uploads. The plan and the apply of one run name
   the same file set.

## Consequences

- Two uploads of the same files have different digests. Each upload was already a
  file set of its own, because the manifest holds the ID of its configuration
  version. No code shared a file set by its digest.
- A file set that the server renders, and a source from Git, keep a digest that
  anyone with the same content can compute.
- A person who can open the manifest can still test a guess with the hashes in it.
  A redaction keeps the manifest (ADR 199 decision 9). So a leaked secret must
  still be changed.
- The size of the tar file stays in plain text. It tells the total size of the
  files in steps of 512 bytes, and it confirms no content.
- No version is released, so no stored file set needs a conversion.

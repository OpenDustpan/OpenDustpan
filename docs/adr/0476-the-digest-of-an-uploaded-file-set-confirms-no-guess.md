# 476. The digest of an uploaded file set confirms no guess

Status: proposed · 2026-12-26. The owner decides. No code of this ADR merges before the answer

Changes:

- Extends ADR 199 decision 2: the manifest of an upload holds a value that the upload token gives.
- Changes ADR 199 decision 3: equal files give equal bytes only inside one upload, or for a file set that the server renders.

## Question for the owner

RFC 74 section 7 weighed the cost of a digest in plain text and kept the digest,
because it is then reproducible (constraint 3). The owner accepted that option on
18 October 2026. This ADR asks for another answer for uploads only. The reason
is a fact that the RFC does not have: a guess needs the digest alone, and not
the manifest.

- **A (recommended):** the decision below.
- **B:** the plain digest stays for uploads. The documentation says that a copy of
  the database can confirm a guess of a small secret in an upload.

## Context

The digest of a file set is the SHA-256 of its manifest (ADR 199 decision 2).
The manifest holds the path, the mode, the size and the SHA-256 of each file.
The server seals the manifest, but the digest stays in plain text in the database
and in each backup.

An upload from a laptop can hold a secret, for example a password in a
`.tfvars` file. A person can have a copy of the database and know the other
files. For each candidate password this person builds the manifest and compares
the digest. A match confirms the password. A review showed this with the real
converter on 26 December 2026.

No route stores an upload yet.

## Decision

1. **The manifest of an upload holds a value that the upload token gives.** The
   value is an HMAC-SHA256. Its key is the upload token. Its message is a label for
   this use and the ID of the configuration version. The token has 256 random
   bits, and the server stores only its hash. So the digest of an upload confirms
   no guess to a person who has only the database.
2. **No token, no file set.** The server makes the file set of an upload only
   in a request with a live upload token. It never stores an upload with a digest
   that has no such value.
3. **The value is only in the sealed manifest.** It is in no log, audit entry,
   error or column, and in no answer of the API. The one exception is the
   manifest that the server gives to the launcher of the job.
4. **The producer decides whether the value must be there.** The format has a
   list of the producers. A producer of uploads needs the value. A producer of the
   server must not have it. The writer and the launcher each refuse a file set
   that breaks this rule, and a producer that is not on the list.

## Consequences

- The same bytes with the same token give the same digest. A repeated upload, and
  two uploads at the same time, name one file set.
- Two uploads of the same files to two configuration versions have two digests.
  This is so today, because the manifest holds the ID of the version. No code
  shares a file set by its digest.
- A file set that the server renders, and a source from Git, keep a digest that
  anyone with the same content can compute. So constraints 1 and 3 of RFC 74 hold
  for them.
- **The limit that stays:** a person who has the database and also the upload
  token can test a guess. The token belongs to the person who uploads. It ends
  for uploads after 15 minutes, but a copy of it stays useful for a guess. The MAC
  of the uploaded bytes has the same limit.
- A person who can open the manifest can test a guess with the hashes in it. A
  redaction keeps the manifest (ADR 199 decision 9). So a person must still change
  a leaked secret.
- No version is released, so no stored file set needs a conversion.

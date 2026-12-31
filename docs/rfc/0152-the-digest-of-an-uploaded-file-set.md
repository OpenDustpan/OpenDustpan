---
rfc: 152
title: The digest of an uploaded file set confirms a guess of a small secret
status: accepted
adr: 475
created: 2026-12-26
---

# RFC 152. The digest of an uploaded file set confirms a guess of a small secret

Status: accepted. [ADR 475](../adr/0475-the-digest-of-an-uploaded-file-set.md) records the confidentiality decision and the use of option A. Issue #4117.

## Problem

ADR 254 decision 3 makes each configuration that OpenTofu uploads a **file set**. ADR 199
decision 2 names a file set by its digest: the SHA-256 of its manifest. The manifest holds the path,
the mode, the size and the SHA-256 of each file. The server seals the manifest, but the digest stays
in plain text in the database and in each backup.

An upload from a laptop can hold a secret, for example a password in a `.tfvars` file. A person can
have a copy of the database and know the other files. For each candidate password, this person builds
the manifest and compares the digest. A match confirms the password. A review showed this with the
real converter on 26 December 2026.

RFC 74 section 7 weighed the cost of a digest in plain text. It names the cost for "a person who sees
the manifest" and keeps the digest, because it is then reproducible (constraint 3). The owner
accepted that option on 18 October 2026. The new fact is that a guess needs the digest alone.

No route stores an upload yet, so no installation has this fault today.

## Constraints

1. The launcher checks the manifest against the digest (ADR 199 decision 7). It has no key of the
   server.
2. A repeated upload of the same bytes ends with one file set, also after a crash of the server
   between two writes. OpenTofu sends a request again after a lost answer.
3. A file set that the server renders stays reproducible (RFC 74 constraints 1 and 3). It holds no
   secret value.

## Options

### A. The manifest of an upload holds a value that the upload token gives (recommended)

The value is an HMAC-SHA256. Its key is the upload token. Its message is a label for this use and the
ID of the configuration version. The token has 256 random bits, and the server stores only its hash.

- Gives: a person who has only the database cannot test a guess. The same bytes with the same token
  give the same digest, so constraint 2 holds with no new step.
- Costs: the digest of an upload is not reproducible from its files alone. ADR 199 decision 3, "The
  same content gives the same bytes", is then true only inside one upload and for a file set that
  the server renders. No code compares the digests of two uploads. The manifest already holds the ID
  of the configuration version, so two uploads of equal files have two digests today.
- The limit that stays: a person who has the database and also the upload token can test a guess. The
  token is a part of the upload URL. OpenTofu has it, and the log of a proxy before the server can
  hold it. After 15 minutes the token takes no upload, but it still helps with a guess. The MAC of the
  uploaded bytes has the same limit.

### B. A new random value for each conversion

- Gives: also the limit of option A goes away.
- Costs: a repeat after a crash makes a second file set with another digest. Somebody must then redact
  one. A wrong choice there destroys the file set in use.

### C. The plain digest stays

- Gives: no change.
- Costs: a copy of the database can confirm a guess of a small secret in an upload. The documentation
  must say so.

In each option, a person who can open the manifest can test a guess with the hashes in it, and a
redaction keeps the manifest (ADR 199 decision 9). So a person must change a leaked secret.

## Proposal

Option A, for uploads only. The producer in the manifest decides whether the value must be there, and
the writer and the launcher refuse a file set that breaks this rule. The value is in no log, audit
entry, error or column. The OpenSpec change `upload-digest-confirms-no-guess` holds the design. ADR 475
extends ADR 199 decision 2 and changes its decision 3.

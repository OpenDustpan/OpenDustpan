# 474. Keep the digest of an uploaded file set private

Status: accepted · 2026-12-30

Changes:

- Extends ADR 199 decision 2: the sealed manifest of an upload includes a value derived from its upload token.
- Changes ADR 199 decision 3: identical bytes are reproducible within one upload.

## Context

A configuration version can include a password in a file. Sealing the archive
alone leaves the file set digest in database backups. [RFC 152](../rfc/0152-the-digest-of-an-uploaded-file-set.md)
explains why this can reveal the password and why a retry after a crash must
find the same file set.

## Decision

1. **Confidentiality (owner).** Keep the file set digest within the scope of
   the unit and the job authorized to use the file set. Do not disclose it
   through general logs, error text or an answer to a caller without access.
   A database copy on its own must not let a reader confirm a guess of an
   uploaded secret.
2. **Upload format.** Use RFC 152 option A to meet that requirement. Include
   a value derived from the upload token and configuration version ID in the
   sealed manifest. The digest remains the SHA-256 of the manifest. The
   launcher verifies that digest without receiving the token.
3. **Retries.** Sending the same bytes to the same live upload URL produces
   the same file set. Different configuration versions have distinct digests.
   The rule for files rendered by the server stays unchanged.

## Consequences

The database keeps the digest as a reference. Protect access to the records
and backups. Keep the token and upload URL out of logs. Someone with both the
token and a database copy can still confirm a guess after the token expires.

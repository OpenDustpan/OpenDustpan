# The digest of an uploaded file set confirms no guess

## Why

A developer runs `tofu plan` with a workspace that plans on a runner. OpenTofu uploads the directory, and a `.tfvars` file in it can hold a password. The server seals the files. It stores the digest of the file set in plain text, because the job, the record and the audit log name the file set by it.

An operator keeps backups of the database. A person who gets such a backup, and who knows the repository, can compute the digest for each candidate password and compare. No key is needed. So the backup confirms the password, although each file is sealed.

The user path does not change: no command, API field, message or docs step is new for the developer. The upload has no route yet, so no stored digest has this fault today.

## What changes

- The manifest of an upload holds an HMAC-SHA256 with the upload token as the key. The server stores only the hash of the token.
- The format has a list of its producers. The producer decides whether the value must be there. The writer and the reader refuse the other case, and a producer that is not on the list.
- The server checks the token, its end and the bytes of an earlier upload before it converts an archive. Only a refusal of the archive ends the version. A fault of the server does not.
- The text forms of a file set and of its producer omit the digest and all bytes of the manifest. Only the authorized unit or job can read the digest. General logs, errors and denial entries omit it.

It is part of #4117. The code comes with, or right before, part 5 of `cli-driven-remote-execution`, which adds the upload route. The route does not go live before this change.

The configuration version stores `body_mac` for retries. #5899 landed this prerequisite on 27 December. Both SQL schemas on main and on #6298 use it. The MAC covers the body. The separate manifest digest still needs this change.

## What the server keeps about an upload

Each value outside the seal, with the answer to "does it confirm a guess of the content to a person with a copy of the database?":

| Value | Where | Confirms a guess |
| --- | --- | --- |
| Digest of the file set, the plain SHA-256 of the manifest | the record, the configuration version, the job, the history item, the item key, the redaction, the key of the blob, the audit entries, the assignment of the launcher | **Yes today.** No after this change, because each place holds the same digest |
| SHA-256 of the tar file | only in the sealed manifest | No |
| Path, mode, size and SHA-256 of each file | only in the sealed manifest | No |
| Size of the plain tar file | the record | No. It tells the total size in steps of 512 bytes |
| Length of the sealed manifest | the record | No. It can show the number of digits of a file size |
| Size and MD5 of the stored tar file | the record, the manifest of a backup | No. Both are of the sealed bytes |
| `body_mac` of the uploaded bytes | the configuration version | No. Its key is the upload token |
| Reason of a refused upload | the configuration version | No. It names an entry by its number |
| Upload attempts of a plan (`plan_upload_attempts`) | a table of plans, not of uploads | No. It holds IDs, two blob keys that are made of IDs, and a time. It holds no hash |

Not in the database, and not a part of this change: the spool file, which is on the disk of the server during one request, and the size of the request body in the log of a proxy.

## ADR check

- **ADR 475** implements the confidentiality decision with RFC 152 option A. “A database copy on its own must not let a reader confirm a guess of an uploaded secret.”
- **ADR 199: File sets.** Current rule includes ADR 286, ADR 310 and ADR 475.
  - Decision 2: "The digest of a file set is `sha256:` and the SHA-256 of the manifest bytes." It stays.
  - Decision 3: "The same content gives the same bytes." ADR 475 changes this rule for uploads only. Retries of one upload give the same bytes. Files rendered by the server retain the original rule.
  - Decision 5: "Two writes of one key give one record." It stays, and a repeated upload uses it.
  - Decision 9: "It keeps the manifest." It stays.
- **RFC 74**, accepted by the owner. Constraint 1: "Two writes of the same content give the same digest." Constraint 3: "The same revision, blueprint version and renderer version give the same bytes and so the same digest". Section 7 on the plain digest: "We propose to keep the plaintext digest." For uploads, this change reverses section 7.
- **ADR 254 decision 3**: "The upload of a configuration version becomes a file set of the unit (ADR 199)." It names no digest. No conflict. Chain: ADR 300, ADR 310, ADR 350, ADR 452. None of them changes decision 3.
- **ADR 286**: decisions 1 to 3 are of the owner. They rename words. `rg -i "digest|same content|same bytes" docs/adr/0286-*` finds nothing.
- **ADR 310 decision 4** (owner): "Non-git sources: API upload, then OCI (compare Pulumi no-code stacks)". It asks for uploads and says nothing of equal digests. The same `rg` finds nothing in ADR 310.

## Open questions

none

## Questions considered

- Why change the digest? The owner requires confidentiality within the authorization boundary. ADR 475 uses option A to preserve retries and protect the content when a backup is copied.

- Is a random value for each conversion better? No. A repeat after a crash between the two transactions of an upload would make a second file set, and somebody must then redact one. A wrong choice there destroys the file set in use.
- Does the manifest need a new schema version? No. No release has the format, and no launcher unpacks a file set yet.
- Does a keyed digest do the same? The launcher checks the manifest against the digest, so it would need the key. A value in the manifest gives the launcher no new secret channel.

# The digest of an uploaded file set confirms no guess

## Why

A developer runs `tofu plan` with a workspace that plans on a runner. OpenTofu uploads the directory, and a `.tfvars` file in it can hold a password. The server seals the files. It stores the digest of the file set in plain text, because the job, the record and the audit log name the file set by it.

An operator keeps backups of the database. A person who gets such a backup, and who knows the repository, can compute the digest for each candidate password and compare. No key is needed. So the backup confirms the password, although each file is sealed.

The user path does not change: no command, API field, message or docs step is new for the developer. The upload has no route yet, so no stored digest has this fault today.

## What changes

- The manifest of an upload holds 32 random bytes. The server makes them for each upload.
- The format has a list of its producers. The producer decides whether the random value must be there. The writer and the reader refuse the other case, and a producer that is not on the list.
- A repeated upload is compared with the MAC of its first bytes before the server makes a file set.

It is part of #4117. The code comes with, or right before, part 5 of `cli-driven-remote-execution`, which adds the upload route. The route does not go live before this change.

## What the server keeps about an upload

Each value outside the seal, with the answer to "does it confirm a guess of the content to a person with a copy of the database?":

| Value | Where | Confirms a guess |
| --- | --- | --- |
| Digest of the file set, the plain SHA-256 of the manifest | the record, the configuration version, the job, the history item, the audit entries, the assignment of the launcher | **Yes today.** No after this change, because each place holds the same digest |
| SHA-256 of the tar file | only in the sealed manifest | No |
| Path, mode, size and SHA-256 of each file | only in the sealed manifest | No |
| Size of the plain tar file | the record | No. It tells the total size in steps of 512 bytes |
| Size and MD5 of the stored tar file | the record, the manifest of a backup | No. Both are of the sealed bytes |
| `body_mac` of the uploaded bytes | the configuration version | No. Its key is the upload token, and the server stores only the hash of the token |
| Reason of a refused upload | the configuration version | No. It names an entry by its number |
| Upload attempts of a plan (`plan_upload_attempts`) | a table of plans, not of uploads | No. It holds IDs, two blob keys that are made of IDs, and a time. It holds no hash |

## ADR check

- **ADR 476** (lead). Decisions 1 to 4 are this change.
- **ADR 199: File sets.** The owner accepted option A of RFC 74 and the Linux runners. Its decisions have no owner tag of their own. Chain: ADR 286, ADR 310, ADR 476.
  - Decision 2: "The digest of a file set is `sha256:` and the SHA-256 of the manifest bytes." It stays.
  - Decision 3: "The same content gives the same bytes." ADR 476 limits it to a file set that the server renders.
  - Decision 5: "Two writes of one key give one record." It stays. Two uploads have two keys.
  - Decision 9: "It keeps the manifest." It stays.
- **ADR 254 decision 3**: "The upload of a configuration version becomes a file set of the unit (ADR 199)." It names no digest. No conflict.
- **ADR 286**: decisions 1 to 3 are of the owner. They rename words. `rg -i "digest|same content|same bytes" docs/adr/0286-*` finds nothing.
- **ADR 310 decision 4** (owner): "Non-git sources: API upload, then OCI (compare Pulumi no-code stacks)". It asks for uploads and says nothing of equal digests. The same `rg` finds nothing in ADR 310.

## Open questions

Open questions: none

- Does the manifest need a new schema version? No. No release has the format, and no launcher unpacks a file set yet.
- Can the value come from the upload token, so that a retry gives the same digest? Not needed. The MAC finds the retry, and a value from the random source has no link to a capability.
- Does a keyed digest do the same? The launcher checks the manifest against the digest, so it would need the key. A value in the manifest gives the launcher no new secret channel.

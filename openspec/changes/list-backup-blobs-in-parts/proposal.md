# List the blobs of a backup in parts

Issue: #5777. Prepares #5708.

## Why

**Persona: operator.** An operator runs `opendustpan backup` for an installation that has many blobs, and must get a backup that restores.

1. **CLI.** The operator runs `opendustpan backup`. On main, the command fails at its end with "manifest of backup <id> is larger than 67108864 bytes: backup data is corrupt". The server copied each blob before that. The next backup fails in the same way.
2. **CLI.** The operator runs `opendustpan restore`. The restore makes a backup of the live data first, so it stops too. This is by reading `pkg/backup`, and not from a run.
3. **API.** A client reads `GET /api/dustpan/v1/backups/{id}`. The answer holds the whole blob list. The CLI refuses an answer above 64 MiB.

Evidence: a test on main at `5f6b255ce` makes a backup of 450,000 item keys with a generated export and a target that keeps only the names of the blobs. The output:

```text
large_blob_list_test.go:97: copied blobs: 450000
large_blob_list_test.go:99: backup of 450000 blobs = "" (""), backup failed: manifest of backup bkp-many is larger than 67108864 bytes: backup data is corrupt, want succeeded
--- FAIL: TestBackupOfAnInstallationWithManyBlobs (3.95s)
```

An entry of an item key has 154 bytes, so about 435,000 entries fill the limit.

After this change:

| Case | Answer | What helps |
| --- | --- | --- |
| An installation has more than 10 million blobs | The backup fails before the first copy. The text names the list and the limit | Delete and purge the stacks and workspaces that nobody needs, or set a shorter `--plan-retention` or `--job-log-retention`. Then run `opendustpan backup` again |
| An installation has 8 million blobs or more, up to the limit | The backup succeeds with the warning `backup-list-near-limit`. It names the list, the number and the limit | Delete and purge the stacks and workspaces that nobody needs, set a shorter `--plan-retention` or `--job-log-retention`, or move units to a second installation |
| A part is missing, cut, changed or in the place of another part | `opendustpan backup check` and the restore stop with `backup.corrupt`. The live data does not change | Restore another backup |
| The backup has format 3 | The restore stops, as now for each unknown format | Run `opendustpan backup` again on the source installation |

## What changes

- The blobs, the damaged blobs and the registry files of a backup go into parts of 10,000 entries. The manifest names each part with its number of entries, its size and its SHA-256.
- Each blob entry has the SHA-256 of the stored bytes. The backup, the check and the restore compare it.
- One function reads and checks all parts of the three lists. The end step of a backup, the check and the stage step of a restore call it, so no bad part is found first in maintenance mode.
- The writer decodes each part and the manifest with the function of the reader before it stores them.
- Each other list of the manifest gets a limit that the writer and the reader share.
- From 80 percent of a limit on, a backup warns: in the API, in the CLI, in the log and in a metric.
- A restore and a check read the blob list one part at a time.
- The manifest format goes from 3 to 4, one time. The place for an authentication is decided now, so #5708 needs no new format.
- The API answers give numbers and no list. The CLI reads these numbers.
- The stage step of a restore writes an audit entry with the SHA-256 of the manifest, and the end and the failure entries name it (issue #5854).

## The other lists of the manifest

This is the result of reading the writer and the reader on main.

| List | Limit of the writer on main | Limit of the reader on main | Same fault |
| --- | --- | --- | --- |
| `blobs` | none | 64 MiB for the manifest | yes |
| `damaged` | none. One entry for each missing or changed live blob, in a backup before a restore | the same | yes. With a wrong blob store setting it has an entry for each blob |
| `registryFiles` | bytes only: 512 MiB for a file, 2 GiB for a namespace | the same bytes | yes, with many small files or many namespaces |
| `unverified` | 10,000 | none. It writes an audit event and goes on | no, but the two rules differ |
| `wrapperIds` | none on main. 1,000 with #5592 | the same | solved by #5592 |
| `primaryInstallations` | none | none | no. It has one entry for each installation, and not for each namespace |
| `sqlFiles`, `rowCounts` | one for each table | the reader compares them with the table list | no |

## Out of scope

- The authentication of a backup (#5708). The project owner decides it.
- The memory for the references of all blobs in the writer and in the check of the staged data. The limit of 10 million blobs is there for this reason. The design gives the number.
- The objects that a failed or canceled backup leaves in the target (issue #5853).
- A setting that deletes old versions of a state. No such setting exists on main: the retention settings are for deleted units, plans, job logs and decision records. So the ways to get below the limit are the ones in the table above.

## Conditions

These merge first. Without them, this change is not complete or breaks a user:

- **#5852**, the read of the manifest after the swap with no comparison. Pull request #5896.
- **#5878**, the backup before a restore that stopped at a lost registry file. Pull request #6133 fixed it, and it is on main. The scenario "Lost release file" keeps that behavior.
- **The console** accepts the two forms of the answer: `manifest.blobs` as a list, or `manifest.blobCount` and `manifest.blobBytes`. It reads only `manifest.blobs` today, for the number and the sum of the bytes, and shows an error without that list. Console #323 does it. It merges first, and then pull request 3 of this change, which changes the format.

## ADR check

The project owner accepted ADR 460 on 2026-12-22, with the words "the backup change is approved". The ADR says which five facts the owner was told and which decisions the lead made. The project owner decided ADR 253 (its status line says so) and the format of ADR 42, so this change needed that yes.

- **ADR 30 decision 6.** "It holds a format number, the backup ID, [...] and the key, size and MD5 of each blob." and "The format is internal in this milestone." ADR 460 changes it: the manifest names the parts. Decision 5 stays: "The server writes the manifest last."
- **ADR 30 decision 2.** "It then copies each blob that the SQL data names." No change.
- **ADR 42 decision 4.** "The manifest format number goes to 2." "Restore refuses a manifest with format 1, before it changes anything". ADR 460 changes the number to 4. The refusal of another number stays.
- **ADR 253 decision 2.** "The manifest format number rises from 2 to 3." "There is no conversion and no compatibility path." ADR 460 changes the number to 4. The kind stays a required member. The status line says "The project owner decided it." ADR 389 changes decision 6 only.
- **ADR 253 decision 3.** "The manifest is not authenticated." No change now. #5708 can change it.
- **ADR 212 decision 5.** Each audit entry of a restore names "the SHA-256 of the backup manifest". Main does not write it (issue #5854). This change writes the SHA-256 of the exact bytes, which covers the parts through their hashes. ADR 460 changes one part: the start is two entries. The entry of the accepted request has no SHA-256, because the restore did not pin a manifest yet. The stage step writes the second entry with the SHA-256.
- **ADR 38 decision 3.** The checks before a restore include "every blob that the manifest names: present, with the size and checksum from the manifest". No change in the rule. The names come from the parts.
- **ADR 72.** A shape that no tag shipped needs no upgrade path. Proof: `git tag` gives no line.
- **ADR 281.** The database decides which write counts. A part is under the prefix of its attempt, so a later attempt of the same backup that succeeds deletes it. The parts of a backup that ends failed or canceled stay (issue #5853).

## Open questions

none

Considered and closed:

- **Does the project owner accept ADR 460?** Yes, on 2026-12-22. It changes the format number of ADR 42 and ADR 253, and it sets the limit of 10 million blobs.
- **Is the authentication part of this change?** No. ADR 460 decision 6 gives its place only. The project owner answers #5708. Each answer there fits: a MAC, a signature or both cover the same bytes in the object of their own.
- **Must a key ring or the key-encryption key be known now?** No. The object of the authentication names its key, and the manifest does not.
- **Can an operator still list the blobs?** Yes, from the parts in the target. No code in this repository reads the list from the API: `rg -n "manifest\.blobs|Manifest\.Blobs" internal/cli` gives no line.

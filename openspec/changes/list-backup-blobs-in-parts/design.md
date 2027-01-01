# Design

## The structure that removes the bug class

The fault on main is that the writer and the reader have two rules. This design leaves one rule, the one of the reader, and the writer runs it:

- `encodePart` makes the bytes of a part and then calls `decodePart`, the function of the reader, on these bytes. It returns the bytes only when `decodePart` accepts them.
- `encodeManifest` does the same with `parseManifest`.
- The writer stores only a value of the unexported type `checkedObject`. Only these two functions make one. So no code path stores a manifest or a part that the reader refuses.

This does not find a list that is too long before the copy, because the parts exist only after it. So the collector of the snapshot stops at the limit, before it adds the entry above it. The list in memory never grows above the limit. The service compares the number again before the first copy, and does not rely on the collector.

The reader has one form for the bytes. `parseManifest` and `decodePart` encode the decoded value again and compare the bytes with the input. This is where the strict decode is: `Manifest` has its own `UnmarshalJSON`, which calls `json.Unmarshal`, so `DisallowUnknownFields` on a decoder outside it has no effect. The comparison refuses an unknown member, a member that is there two times, a member name in other case, and other white space. The check of the format number comes before it, so a manifest of another format keeps its own error.

`checkLists(ctx, target, manifest)` reads each part of the three lists one time and checks all rules, also the rules between the lists. It returns the unexported type `checkedLists`, and only it makes one. The end step of a backup, `Check`, the stage step of a restore, and the SDK function `CheckRestore` (`pkg/backup/staging.go`) call it. A check-only restore runs the stage step. The other steps get their pages from a `checkedLists` or from the pinned manifest, and compare the SHA-256 of each part again.

`checkLists` checks these rules between the lists:

- A key is in one of `blobs`, `damaged` and `unverified` only, as `damagedOnce` checks now.
- Each registry file has its blob in `blobs`, with the same size and the same SHA-256, or in `damaged`, with the same size. The backup before a restore records a lost file as damaged. A restore of that backup leaves the file out and names it in `notHeld`. Main does this since the fix of issue #5878. This change keeps it for the list in parts.

## The objects of a backup

```text
backups/<id>/live.json                                    as now
backups/<id>/<attempt>/manifest.json                      format 4
backups/<id>/<attempt>/sql/<table>.jsonl.gz               as now
backups/<id>/<attempt>/lists/blobs/<number>.jsonl         new
backups/<id>/<attempt>/lists/damaged/<number>.jsonl       new
backups/<id>/<attempt>/lists/registry-files/<number>.jsonl  new
blobs/<blob key>                                          as now
```

`<number>` has 5 digits and starts at 00001. A list with no entry has no part.

The write order is: table files, blobs, parts, manifest, check, `live.json`. An authentication (#5708) goes to `backups/<id>/<attempt>/manifest.auth.json` after the manifest and before `live.json`. This change writes no such object, and no reader looks for it.

The names are under the prefix of the attempt. So the fence of the target writes covers them. `cleanupOrphans` deletes the parts of an earlier attempt when a later attempt of the same backup succeeds, and `clearPartial` deletes them when the same attempt runs again. This needs no new code. It does not cover a backup that ends failed or canceled: its parts stay in the target, as its table files do on main (issue #5853).

A target with object lock refuses a delete. Then `clearPartial` fails, and with it the write step. This is the same on main for the table files.

## How a reader uses a part

1. The reader takes the entry at position n of the list in the manifest. It makes the key of the part from the attempt, the list and n. The manifest cannot name a key, so a changed manifest cannot point to another object.
2. It reads at most the size of the entry and one more byte. The manifest check refused a size above 8 MiB before.
3. It compares the size and the SHA-256. A difference is `ErrCorrupt`.
4. It decodes the lines from the bytes in memory. It refuses an entry that is not valid, a number of entries other than the manifest says, bytes that differ from the encoded entries, and a key that is not after the key before it. The key of the blobs and of the damaged blobs is the blob key. The key of a registry file is the pair (namespace, SHA-256). The last key of a part goes into the check of the next part.
5. It gives the entries to the caller.

The check and the use are on the same bytes in memory, so a change of the target between them has no effect. Each step of a restore reads the parts again against the pinned manifest.

A part can change after the check step. The step that reads it then stops:

- **Before the swap.** The live rows do not change. The blobs of the parts before the bad part can be in the live store. Their bytes are the bytes that the check accepted, and no row names a blob that only the backup has.
- **After the swap.** The end step checks each blob that the restored data names, and copies a missing one. A bad part ends the restore failed. The database is restored, and blobs of that part and of later parts can be missing. The error text says this and names the command for the backup from before the restore. The end step reads all parts one time before it writes the first blob, so a part that is bad at its start causes no write.

On main, the end step does not compare the manifest with the pinned one (issue #5852). The fix of that issue is a condition for this change.

## The users of the list

| User on main | After this change |
| --- | --- |
| `Check`, `verifyTargetBlobs`, `refuseKeys`, `copyBlobs`, `checkNamedBlobs` | One part at a time |
| `damagedOnce`, `findingsOf` | A merge of the two sorted lists. `unverified` is a set of at most 10,000 keys |
| `restoreWant`, `checkStagedBlobs` (SQLite), `checkStagedBlobRefs` (PostgreSQL) | One function, `backup.CompareBlobs`. The wanted list is `blobs` and `damaged` together, because the rows of a backup before a restore name both. `BlobPages` gives the merge of the two sorted lists. The function sorts the staged references and merges them with it. The two copies in the adapters go away |
| The search for an item key (#5592) | It takes the records in pages of 10,000 and looks for the blobs of one page in the list. The first page is sufficient when one of its blobs is in the backup |
| `restoreRegistryFiles` | One namespace at a time. The entries are sorted by namespace and SHA-256 |
| `manifestDigest` | The SHA-256 of the exact bytes of `manifest.json` |
| `GET /backups/{id}`, `GET /restores/{id}` | Numbers from the manifest. They read no part |

## Limits

One table of constants in `pkg/backup/manifest_limits.go`. `maxBackupLimits` is the only value of the type `backupLimits` outside the tests. The writer and the reader get the same value from the service, so a test with a small limit covers both.

| Limit | Value | Why |
| --- | --- | --- |
| Entries in a part | 10,000 | |
| Size of a part | 8 MiB | A blob key has at most 512 bytes, so 10,000 blob entries have about 6.9 MB at most |
| Entries of a list | 10,000,000, so 1,000 parts | The writer holds one reference for each blob. See "Memory" |
| Key IDs, primary installations | 1,000 each, 256 bytes each | #5592 has this for the key IDs |
| `unverified` | 10,000 | `MaxUnverifiedKeys`. At most about 5.2 MB |
| Manifest | 16 MiB | Above the sum of the lists above and the table files. A test makes the largest manifest that the other limits allow, and the reader accepts it |

### Warning before a limit

`backupLimits` has one function for the warning: `warnFrom(limit) = limit / 10 * 8`. So the number for the warning has no constant of its own. A list warns when its number of entries is `warnFrom` or more.

| List | Warns from | Limit |
| --- | --- | --- |
| `blobs`, `damaged`, `registryFiles` | 8,000,000 | 10,000,000 |
| `unverified` | 8,000 | 10,000 |
| `wrapperIds`, `primaryInstallations` | 800 | 1,000 |

`sqlFiles` and `rowCounts` have one entry for each table of the server, so they have no warning.

One function, `nearLimits(manifest)`, gives the warnings from the numbers in the manifest. The backup row stores nothing new. These places use it:

- **API.** The answer of `GET /api/dustpan/v1/backups/{id}` has `warnings`. The list is empty when there is none.
- **CLI.** `opendustpan backup` prints one line for each warning and exits with 0.
- **Log.** The end step of a backup writes one line with the level warn. It has the backup ID and each list with its number and its limit. A backup with no warning writes no such line.
- **Metric.** `dustpan_backup_list_entries` and `dustpan_backup_list_limit` are gauges with the label `list`. The label has only the 6 names of the table, so it holds no text of a user (ADR 32). A process sets them when it ends a backup with success, and has no value before that. With several instances, the instance that ran the last backup has the value. `docs/guides/observe.md` gives an alert for the two.

### Memory

The encoded lists need one part in memory. The references of all blobs do not get smaller with this change.

Measured on 2026-12-22 with a small Go program that appends 1,000,000 references with a key of 80 bytes. It is not a measurement of a backup:

| Reference | Live heap for 1 million | By calculation for 10 million |
| --- | --- | --- |
| As on main | 134 MB | 1.3 GB |
| With the SHA-256 | 164 MB | 1.6 GB |

The program had 432 MB of heap from the system at the end, because a slice grows by copies. So the peak of a backup can be 2 to 3 times the live heap: 3 to 5 GB at 10 million blobs, by calculation. The list of the damaged blobs adds to it. A server with 4 GB of memory can stop below the limit. Task 3.1 measures a backup of 450,000 blobs and writes the number into the guide.

A restore on main accepts more than 10,000 unverified keys and writes an audit event, for manifests of an earlier version. No such version has a tag, and format 4 refuses its manifests. So the reader refuses more than 10,000, and `recordUnverifiedOverLimit` goes away.

## Hostile cases

A backup has no authentication. A person who writes to the target can make a part and its hash fit together, as with each other object now. This change must not give that person more than they have on main. The memory and the time that one manifest can cost have the limits above. Each case below goes straight to the layer that it names.

| Layer | Hostile input | Result |
| --- | --- | --- |
| Manifest | A size of a part of 0, of -1 and above 8 MiB. 0 entries, 10,001 entries. A part that is not the last one with fewer than 10,000 entries. 1,001 parts. A SHA-256 that is not 64 lowercase hex characters. A list that is missing or null. An unknown member. A sum of entries that does not match the count. A sum that goes above the largest int64. A member two times. White space that the writer does not write | `ErrCorrupt`, before any part is read |
| Part bytes | A missing part, a cut part, one more byte, one changed byte, two parts in each other's place, a part of another backup, a target that sends bytes with no end | `ErrCorrupt`, and at most the size and one byte are read |
| Part entries, with a hash that fits | A key two times, in one part and in two parts. Keys that are not in order. A key outside `namespaces/`. An unknown member. A negative size. An empty line. A line with two values. A `bytes` value of the list that is not the sum of the sizes, and sizes whose sum goes above the largest int64 | `ErrCorrupt` |
| Damaged part | The cases of the blob part. An unknown state. A reason that does not fit the state. A key that is also in `blobs` or in `unverified` | `ErrCorrupt` |
| Registry part | The cases of the blob part. The same SHA-256 two times in one namespace. The namespaces not in order. A file with no blob in `blobs` or `damaged`, or with another size. A size above the limit of a file or of a namespace | `ErrCorrupt` |
| Blob bytes | Bytes with the size and the MD5 of the entry and another SHA-256 | `ErrCorrupt`, and no write to the live store |
| Restore | Each case above, for each of the three lists | The restore fails in the stage step. The live data does not change and maintenance mode does not start |
| Change after the check | A part that changes between the check step and the copy | The copy step stops, and writes no live blob from that part |

## Contract

The manifest has format 4. The members `blobs`, `damaged` and `registryFiles` change. The other members stay as they are.

```json
{
  "format": 4,
  "blobs": {"count": 25000, "bytes": 731000000, "parts": [
    {"entries": 10000, "size": 2310000, "sha256": "<64 lowercase hex>"},
    {"entries": 10000, "size": 2310000, "sha256": "<64 lowercase hex>"},
    {"entries": 5000, "size": 1155000, "sha256": "<64 lowercase hex>"}]},
  "damaged": {"count": 0, "bytes": 0, "parts": []},
  "registryFiles": {"version": 1, "count": 0, "bytes": 0, "parts": []}
}
```

The three members are required. `bytes` is the sum of the sizes of the named blobs or files. A line of a part is one JSON object and ends with one line feed:

- `blobs`: `{"key", "size", "md5", "sha256", "sealed"}`. `sha256` is new: the SHA-256 of the stored bytes in the target, in lowercase hex. For a sealed blob, these are the sealed bytes, as for `size` and `md5`.
- `damaged`: `{"key", "state", "reason", "md5", "size", "sealed"}`, as an entry on main.
- `registry-files`: `{"namespace", "sha256", "size", "release", "version"}`. The namespace ID was the key of the section on main.

The port in `pkg/backup`:

```go
// BlobPages gives the blob references of a backup in the order of their keys.
type BlobPages interface {
	// Count returns the number of references.
	Count() int64
	// Visit calls page with each page of references, in order. The page is
	// valid only during the call. Visit stops at the first error of page and
	// returns it. A part that does not match the manifest is ErrCorrupt.
	Visit(ctx context.Context, page func(refs []BlobRef) error) error
}

// StageWant is what the staged data must hold. Summary.Blobs is empty: the
// references are in Blobs.
type StageWant struct {
	Blobs   BlobPages
	Summary Summary
}

// StagePortable changes the type of want from Summary to StageWant.
StagePortable(ctx context.Context, open PortableOpener, want StageWant, files []PortableFile, opts StageOptions) (Summary, error)

// WantOf returns the StageWant of a summary that holds its references in
// memory, in pages of 10,000.
func WantOf(sum Summary) StageWant

// CompareBlobs returns ErrCorrupt when staged and want do not name the same
// keys with the same seal flag, and the same size and MD5 for a key that is
// not sealed. The rows hold no SHA-256, so it does not compare one. It sorts staged in place.
func CompareBlobs(ctx context.Context, staged []BlobRef, want BlobPages) error
```

New sentinel: `ErrListTooLong`. A `*ListTooLongError` matches it and has `List` and `Limit`. It has no number of entries, because the collector stops at the limit. The code of the failed backup is `backup.list-too-long`, with the arguments `list` and `limit`. The text is: "The installation has more than <limit> entries for the list "<list>" of a backup. The backup copied no blob. Delete and purge the stacks and workspaces that nobody needs, then run opendustpan backup again."

The audit entries of a restore, on the object text that they have now:

| Entry | Written by | Manifest |
| --- | --- | --- |
| The accepted request (`requested`) | The API handler, as now | None. The handler reads the manifest for the check of the kind, but the restore did not pin it |
| `restore <id> of backup <id> started, manifest sha256:<64 lowercase hex>` (new) | The stage step, right after the pin and before any other check, into the live log | Yes |
| The end entry and the failure entry | As now | ` manifest sha256:<64 lowercase hex>`, or ` manifest not read` when the restore pinned none |

The stage step writes the new entry with a direct append to the live log. An event of `RecordRestoreEvent` reaches the log only at the end of the restore. When the append fails, the step fails and tries again: no restore goes on without this entry. A step that runs again writes the entry again. This repeat is accepted. Two entries of one restore with two SHA-256 values show that the manifest changed between the tries.

A restore that refuses a manifest or a part ends with a failure entry with the outcome `denied` and the code `backup.corrupt` as its reason. On main the outcome is `failure`. The outcome `failure` stays for an error that is not a refusal, for example a target that does not answer.

The API: `manifest` in the answers of `GET /api/dustpan/v1/backups/{id}` and `GET /api/dustpan/v1/restores/{id}` becomes its own type. The paths, the actions and the status codes do not change. The names in the table are fixed: the console uses them.

`blobCount` and `blobBytes` do not include the damaged blobs, because the backup holds no copy of them. The API description says this.

| Member | Before | After |
| --- | --- | --- |
| `blobs` | the list | removed |
| `damaged` | the list | removed |
| `registryFiles` | the sections | removed |
| `blobCount`, `blobBytes` | - | number, bytes |
| `damagedCount` | - | number |
| `registryFileCount`, `registryFileBytes` | - | number, bytes |
| `unverified` | the list | the list stays, with its limit of 10,000 |
| `unverifiedCount` | - | number |

Next to `manifest`, the answer of `GET /api/dustpan/v1/backups/{id}` on main has `unverifiedKeyCount` and `unverifiedKeyLimit`. The answer of a restore has no such number. This change removes `unverifiedKeyCount`, so that the number has one place. The console, the CLI and the e2e suite do not read it. `unverifiedKeyLimit` stays.

The six new members have one rule: `manifest` always has each of them, also with the value 0. The Go fields have no `omitempty`, and the API description lists the six names under `required`. The console refuses a manifest without `damagedCount`.

A backup that has no manifest yet, for example one that runs or that failed, has no member `manifest` in its answer, as on main. It never has a `manifest` with zeros. So a zero always means a finished backup with no such object.

The answer of `GET /api/dustpan/v1/backups/{id}` also gets `warnings`, next to `manifest`:

```json
"warnings": [{
  "code": "backup-list-near-limit",
  "list": "blobs",
  "count": 8000000,
  "limit": 10000000,
  "text": "The list \"blobs\" of this backup has 8000000 entries. A backup with more than 10000000 entries fails. Delete and purge the stacks and workspaces that nobody needs."
}]
```

The CLI prints the text of each warning on stderr, with "warning: " before it.

The CLI output does not change, except for the warnings. The CLI reads the two registry file numbers from the answer. `MaxManifestAnswerBytes` goes from 64 MiB to 16 MiB, the limit of a manifest.

## Round trips

A write under `backups/` reads the claim one time. So a backup makes one more statement for each part. A small installation has one part for the blobs. The model in `internal/servertest/roundtrips_test.go` gets this number as a function of the number of blobs. The number for 3 and for 30 stacks is the same.

## Order of the pull requests

Each one is safe alone on main.

1. The stores take `BlobPages`, over the manifest of format 3, and compare with one function. No change of the format and no change of behavior. The changed port gets its conformance cases. The users of the list in `pkg/backup` follow in pull request 3: a manifest of format 3 can hold its keys in any order, and the merge of the lists needs the order. Pull requests 1 and 2 do not lower the memory of a backup or of a restore. Until pull request 3, these users still load the complete list: `Check`, `verifyTargetBlobs`, `refuseKeys`, `copyBlobs`, `checkNamedBlobs`, `damagedOnce`, `findingsOf`, `restoreWant` and the API answers.
2. The part encoder, the part decoder and the limits, with their hostile cases. The server does not use them yet.
3. The change of the format: the writer, the reader, the API, the CLI, the docs page and the e2e step, in one pull request. A server between two of these would write a backup that it cannot read.

The console change is in its own repository. The console must accept the two forms before pull request 3 merges: `manifest.blobs` as a list, or `manifest.blobCount` and `manifest.blobBytes`.

The fix of issue #5852 merges before pull request 1. The fix of issue #5878 is on main.

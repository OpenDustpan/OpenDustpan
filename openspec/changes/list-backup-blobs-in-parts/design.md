# Design

## The structure that removes the bug class

The fault on main is that the writer and the reader have two rules. This design leaves one rule, the one of the reader, and the writer runs it:

- `encodePart` makes the bytes of a part and then calls `decodePart`, the function of the reader, on these bytes. It returns the bytes only when `decodePart` accepts them.
- `encodeManifest` does the same with `parseManifest`.
- The writer stores only a value of the unexported type `checkedObject`. Only these two functions make one. So no code path stores a manifest or a part that the reader refuses.

This does not find a list that is too long before the copy, because the parts exist only after it. So `refuseExport`, which runs before the first copy, also compares the numbers with the limits. This check gives the early refusal. The check above is the one that decides.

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

The names are under the prefix of the attempt. So the fence of the target writes covers them, and the clean-up of a stopped attempt deletes them, with no new code.

## How a reader uses a part

1. The reader takes the entry at position n of the list in the manifest. It makes the key of the part from the attempt, the list and n. The manifest cannot name a key, so a changed manifest cannot point to another object.
2. It reads at most the size of the entry and one more byte. The manifest check refused a size above 8 MiB before.
3. It compares the size and the SHA-256. A difference is `ErrCorrupt`.
4. It decodes the lines from the bytes in memory. It refuses an unknown member, an entry that is not valid, a number of entries other than the manifest says, and a key that is not after the key before it. The last key of a part goes into the check of the next part.
5. It gives the entries to the caller.

The check and the use are on the same bytes in memory, so a change of the target between them has no effect. Each step of a restore reads the parts again against the pinned manifest.

## The users of the list

| User on main | After this change |
| --- | --- |
| `Check`, `verifyTargetBlobs`, `refuseKeys`, `copyBlobs`, `checkNamedBlobs` | One part at a time |
| `damagedOnce`, `findingsOf` | A merge of the two sorted lists. `unverified` is a set of at most 10,000 keys |
| `restoreWant`, `checkStagedBlobs` (SQLite), `checkStagedBlobRefs` (PostgreSQL) | One function, `backup.CompareBlobs`. It sorts the staged references and merges them with the parts. The two copies in the adapters go away |
| The search for an item key (#5592) | It takes the records in pages of 10,000 and looks for the blobs of one page in the list. The first page is sufficient when one of its blobs is in the backup |
| `restoreRegistryFiles` | One namespace at a time. The entries are sorted by namespace and SHA-256 |
| `manifestDigest` | The SHA-256 of the exact bytes of `manifest.json` |
| `GET /backups/{id}`, `GET /restores/{id}` | Numbers from the manifest. They read no part |

## Limits

One table of constants in `pkg/backup/manifest_limits.go`. `maxBackupLimits` is the only value of the type `backupLimits` outside the tests. The writer and the reader get the same value from the service, so a test with a small limit covers both.

| Limit | Value | Why |
| --- | --- | --- |
| Entries in a part | 10,000 | |
| Size of a part | 8 MiB | A blob key has at most 512 bytes, so 10,000 blob entries have about 6.1 MB at most |
| Parts of a list | 10,000 | 10,000 part entries have about 1.4 MB |
| Key IDs, primary installations | 1,000 each, 256 bytes each | #5592 has this for the key IDs |
| `unverified` | 10,000 | `MaxUnverifiedKeys`. At most about 5.2 MB |
| Manifest | 16 MiB | Above the sum of the lists above and the table files. A test makes the largest manifest that the other limits allow, and the reader accepts it |

A restore on main accepts more than 10,000 unverified keys and writes an audit event, for manifests of an earlier version. No such version has a tag, and format 4 refuses its manifests. So the reader refuses more than 10,000, and `recordUnverifiedOverLimit` goes away.

## Hostile cases

A backup has no authentication. A person who writes to the target can make a part and its hash fit together, as with each other object now. This change must not give that person more than they have on main. The memory and the time that one manifest can cost have the limits above. Each case below goes straight to the layer that it names.

| Layer | Hostile input | Result |
| --- | --- | --- |
| Manifest | A size of a part of 0, of -1 and above 8 MiB. 0 entries, 10,001 entries. A part that is not the last one with fewer than 10,000 entries. 10,001 parts. A SHA-256 that is not 64 lowercase hex characters. A list that is missing or null. An unknown member. A sum of entries that does not match the count | `ErrCorrupt`, before any part is read |
| Part bytes | A missing part, a cut part, one more byte, one changed byte, two parts in each other's place, a part of another backup, a target that sends bytes with no end | `ErrCorrupt`, and at most the size and one byte are read |
| Part entries, with a hash that fits | A key two times, in one part and in two parts. Keys that are not in order. A key outside `namespaces/`. An unknown member. A negative size. An empty line. A line with two values | `ErrCorrupt` |
| Restore | Each case above | The restore fails in the stage or check step. The live data does not change and maintenance mode does not start |
| Change after the check | A part that changes between the check step and the copy | The copy step stops, and writes no live blob from that part |

## Contract

The manifest has format 4. The members `blobs`, `damaged` and `registryFiles` change. The other members stay as they are.

```json
{
  "format": 4,
  "blobs": {"count": 25000, "bytes": 731000000, "parts": [
    {"entries": 10000, "size": 1540000, "sha256": "<64 lowercase hex>"},
    {"entries": 10000, "size": 1540000, "sha256": "<64 lowercase hex>"},
    {"entries": 5000, "size": 770000, "sha256": "<64 lowercase hex>"}]},
  "damaged": {"count": 0, "bytes": 0, "parts": []},
  "registryFiles": {"version": 1, "count": 0, "bytes": 0, "parts": []}
}
```

The three members are required. `bytes` is the sum of the sizes of the named blobs or files. A line of a part is one JSON object and ends with one line feed:

- `blobs`: `{"key", "size", "md5", "sealed"}`, as an entry on main.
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

// CompareBlobs returns ErrCorrupt when staged and want do not name the same
// keys with the same seal flag, and the same size and MD5 for a key that is
// not sealed. It sorts staged in place.
func CompareBlobs(ctx context.Context, staged []BlobRef, want BlobPages) error
```

New sentinel: `ErrListTooLong`. A `*ListTooLongError` matches it and has `List`, `Count` and `Limit`. The code of the failed backup is `backup.list-too-long`, with the arguments `list`, `count` and `limit`. The text is: "The backup has <count> entries in the list "<list>", more than the limit of <limit>. The backup copied no blob."

The API: `manifest` in the answers of `GET /api/dustpan/v1/backups/{id}` and `GET /api/dustpan/v1/restores/{id}` becomes its own type. The paths, the actions and the status codes do not change.

| Member | Before | After |
| --- | --- | --- |
| `blobs` | the list | removed |
| `damaged` | the list | removed |
| `registryFiles` | the sections | removed |
| `blobCount`, `blobBytes` | - | number, bytes |
| `damagedCount` | - | number |
| `registryFileCount`, `registryFileBytes` | - | number, bytes |

The CLI output does not change. The CLI reads the two registry file numbers from the answer. `MaxManifestAnswerBytes` goes from 64 MiB to 16 MiB, the limit of a manifest.

## Round trips

A write under `backups/` reads the claim one time. So a backup makes one more statement for each part. A small installation has one part for the blobs. The model in `internal/servertest/roundtrips_test.go` gets this number as a function of the number of blobs. The number for 3 and for 30 stacks is the same.

## Order of the pull requests

Each one is safe alone on main.

1. The users of the list take `BlobPages`, over the manifest of format 3. No change of the format and no change of behavior. The changed port gets its conformance cases.
2. The part encoder, the part decoder and the limits, with their hostile cases. The server does not use them yet.
3. The change of the format: the writer, the reader, the API, the CLI, the docs page and the e2e step, in one pull request. A server between two of these would write a backup that it cannot read.

The console change is in its own repository. It goes in before or with pull request 3.

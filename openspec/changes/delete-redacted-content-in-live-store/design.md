## Structure

The bug class is "the server deletes a blob that nobody redacted". The structure that makes it impossible is the unexported type `condemned` in `internal/historyshred`. It holds the blob keys of one redaction, and only one constructor makes it. The function `erase` takes a `condemned` and never a `blob.Key`. The package has no function that lists a blob store.

The constructor refuses the whole redaction when one check fails:

1. The record of the item key is shredded and has the ID that the redaction names. A missing record is accepted, because a restore replaces these records.
2. Each key is valid and is under the directory of the namespace ID of the record.
3. The key blob belongs to the item key ID of the redaction (`secret.ParseItemKeyBlobKey`).
4. No row of another item names one of the keys.

The second bug class is "a caller names the wrong blobs". A caller cannot name a blob: the store reads the keys in the transaction of the redaction, and refuses a request that has some.

golangci-lint does the rest: the `domain` rule keeps drivers out of `internal/historyshred`, and `exhaustruct` finds a missing field.

## Record of the blobs

- The transaction that marks the item also reads its blob rows: the chunks of a log version, the parts of a plan, or the tar file of a file set. It stores the exact keys in `redactions.blob_keys`, in key order.
- It reads the record of the item key and stores the key of the wrapped key in `redactions.key_blob`.
- For a file set, the store makes the key from the ID of the namespace, the tool, the stable ID of the unit, the item and the name of the write. So a caller no longer passes it, and `filesets.CheckRedaction` checks only the state of the upload.
- A log can have 65,536 chunks. So a list of redactions never loads the keys. Only the delete and the route of the keys read them.

A late write cannot bring content back:

- A log version is closed and a plan is complete before a redaction. The store refuses a write after that.
- An upload of a file set that ends after the redaction gets `history.ErrRedacted`, and the vault deletes its own file. Each write has its own key, so it never writes to a deleted key. If the server stops between the two, no row names the file. The sweep of files that no record names deletes it (`cli-driven-remote-execution`, task 2.6c). Its item key is shredded, so nobody can open it.

A reader that already streams the content when the redaction commits can finish: it holds the opened key. When the store ends the stream early, the reader gets an error and no wrong content. A job that asks for the file set after the commit gets `history.ErrRedacted`.

## One try

1. Read the record and its target `@live`. A target that is done ends the try.
2. Check the stored grant of `housekeeping:history-shred` for the action `history:shred` on the unit, and take the fence of the namespace.
3. Read the guard. A backup or a restore that runs ends the try.
4. `StartShred`: one transaction counts the try, stores the time of the next try and appends the audit entry `started`. If it fails, delete nothing.
5. Build `condemned`. Erase the key blob, and then the content, 8 blobs at a time. Each delete takes a lease with a new holder ID (`blobguard.HoldLease`) and releases it. When the key blob fails, go on with the content.
6. When each erase answered nil, `FinishShred`. Otherwise `NoteShredFailure` with the first reason in the order of the list below. Each one stores its audit entry in the same transaction.

A try that ends in step 2 or 3 has one entry with its result and no `started`. It counts as a try.

A stop between any two steps leaves the target pending with a next time. The next try starts at step 1. A blob that is already gone counts as erased.

The next try comes after 5 minutes. Each more failure doubles the pause, up to 24 hours. The schedule `history.shred` runs every 5 minutes. One run reads at most 1,000 redactions and ends after 15 minutes.

The request that redacts an item also makes one try. It has 10 seconds, and the end of the request does not stop it. A failure changes nothing in the answer but the field `deletion`.

Two instances can try the same redaction at the same time. Both deletes are safe, because a missing blob is no error. `FinishShred` on a target that is done changes nothing and writes no entry.

## Store checks

`blob.Eraser` is a port of its own next to `blob.Store`. `Delete` is never used in its place, because it answers nil for a delete marker.

- S3: send HEAD. Not found with no marker is nil. Not found with a delete marker is `ErrVersionsRemain`, with no DELETE. Found: send DELETE, then HEAD again. Found again is `ErrDeleteRefused`, and a marker is `ErrVersionsRemain`. The status 403 is `ErrDeleteRefused`.
- Directory: remove the file, sync the directory, and check that the file is gone.
- A cache in front of a store removes its own copy first, and then asks the store.
- A store that is not an `Eraser` gives the reason `no-erase`.

## States and reasons

The states are `pending`, `done` and `refused`. `refused` is a pending target that needs a person. The server still tries it, with the same pauses.

The list of reasons is closed, in this order of precedence. The table has a CHECK for it.

| Reason | State | Meaning |
| --- | --- | --- |
| `invalid-record` | `refused` | A check of `condemned` failed. |
| `no-keys` | `refused` | The record names no blob. |
| `no-erase` | `refused` | The blob store cannot confirm a delete. |
| `delete-refused` | `refused` | The object is still there after the delete, or the store forbids it. |
| `old-versions-remain` | `refused` | The bucket keeps an old version or a delete marker. |
| `still-used` | `refused` | A row of another item names the blob. |
| `not-allowed` | `pending` | The principal has no grant on the unit. |
| `unreachable` | `pending` | The store does not answer or slows the server down. |
| `backup-running` | `pending` | A backup runs. |
| `restore-running` | `pending` | A restore runs. |
| `time-limit` | `pending` | The try used all its time. |

A redaction has one target for each place. `@live` can be done while a backup target is still pending. So the API names the field `deletion` for the live blob store only, and never says that each copy is gone.

## Storage limit

The storage limit of a workspace (`cli-driven-remote-execution`, task 2.8) counts the bytes of a tar file until its target `@live` is done.

## Audit and metric

Each entry has the action `history:shred`, the subject `housekeeping:history-shred` and the unit as its object. It holds the redaction ID, the target, the number of the try, the count of the keys and the SHA-256 of the sorted keys, one in each line. The entry of a result adds how many blobs are gone and the reason. No entry holds a blob key. The reason `not-allowed` has the outcome denied.

The metric `dustpan_shred_targets_pending` has the label `reason`.

## Restore

A restore can bring a blob of `@live` back. After the swap, the server calls `RequeueShreds` for `@live` in each namespace, so the schedule deletes the blob again. The replay of the redactions in the swap covers the kind `file-set` too: it marks the row and shreds its item key. Both need #6092. The change that lands second adds the call and the test with a real backup.

## Layers of the security code

| Layer | Hostile input | Test |
| --- | --- | --- |
| Store: a redaction request with keys | a key of another item | `RunRedactor`: "a caller names a blob" |
| Store: the keys of a row | a key outside the namespace, or not a valid key | `RunRedactions`: "stored keys" |
| `condemned` | a record with the key of another namespace, of another item key, or of a live item | `TestCondemnedHostile` |
| Grant at the time of the try | a revoked grant | `TestShredNotAllowed` |
| Lease for each blob | a restore that starts during the delete | `TestShredHoldsOneLeasePerBlob` |
| Adapter | an object that is still there after a delete that answered 204 | `blobtest.RunEraser` |
| Route of the keys | a redaction of another namespace, and a caller with no `namespace:read-audit` | `TestRedactionKeysHostile` |

## Contract

```go
// package blob
type Eraser interface {
	// Erase returns nil only when the store then shows no object, no old
	// version and no delete marker under key. A missing object is nil.
	Erase(ctx context.Context, key Key) error
}

var (
	ErrVersionsRemain error // an old version or a delete marker remains
	ErrDeleteRefused  error // the object is still there, or the store forbids the delete
)
```

`Erase` also returns `ErrThrottled` and `ErrInvalidKey`.

```go
// package history
type ShredReason string // the closed list above; "" for none

type ShredFailure struct {
	At      time.Time
	NextTry time.Time
	ID      RedactionID
	Target  string
	Reason  ShredReason
	Started bool // false: this call counts the try
}

type DueShred struct {
	ID        RedactionID
	Namespace namespace.Name
}

// RedactionLog
StartShred(ctx context.Context, id RedactionID, target string, next time.Time, e audit.Entry, fence namespace.Fence) (int64, error)
FinishShred(ctx context.Context, id RedactionID, target string, at time.Time, e audit.Entry, fence namespace.Fence) error
NoteShredFailure(ctx context.Context, f ShredFailure, e audit.Entry, fence namespace.Fence) error
DueShreds(ctx context.Context, now time.Time, after RedactionID, limit int) ([]DueShred, error)
NamedByAnother(ctx context.Context, r Redaction) ([]blob.Key, error)
```

- `StartShred` returns the number of the try, and `ErrShredDone` for a target that is done.
- `FinishShred` on a target that is done returns nil, changes nothing and writes no entry.
- Each method with a fence returns `ErrRedactionNotFound`, `ErrTargetNotFound` and `namespace.ErrFenced`.
- `NoteShredFailure` returns `ErrInvalidRedaction` for a reason that is not in the list.
- `DueShreds` replaces `ListPendingShreds`. It returns no key.
- `Redaction` gets the field `KeyBlob blob.Key`. `ShredTarget` gets `NextTryAt`, and its `LastError` becomes `Reason ShredReason`.
- `Redactor.Redact` returns `ErrInvalidRedaction` for a request that has `Blobs` or `KeyBlob`.

Schema, in the baseline of each dialect:

| Column | SQLite | PostgreSQL | Rule |
| --- | --- | --- | --- |
| `redactions.key_blob` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | empty for a record that a restore found |
| `redaction_targets.next_try_at_ms` | `INTEGER NOT NULL DEFAULT 0` | `bigint NOT NULL DEFAULT 0` | at least 0 |
| `redaction_targets.reason` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | replaces `last_error`; empty or one of the list |

A partial index on `redaction_targets (next_try_at_ms, redaction_id)` for the state `pending` serves `DueShreds`.

API:

- The redacted log version and the redacted plan of a job, and the answer of `POST .../jobs/{job_id}/log-redactions`, get two fields. The action to read them is `job:read`.

```json
{
  "redactionID": "rdx-…",
  "deletion": {
    "state": "pending",
    "reason": "unreachable",
    "attempts": 2,
    "lastTryAt": "2026-12-26T12:00:00Z",
    "nextTryAt": "2026-12-26T12:10:00Z"
  }
}
```

  When the state is `done`, the object has only `state` and `doneAt`.

- `GET /api/dustpan/v1/namespaces/{namespace}/redactions/{redaction_id}/keys?cursor=&limit=`. The action is `namespace:read-audit` on the namespace. The limit is 1 to 1,000, and 1,000 by default. The answer has no ETag. It is `{"redactionID", "count", "sha256", "keys", "nextCursor"}`. The status is 404 with the code `redaction.not-found` for an unknown ID and for the ID of another namespace, and 400 for a limit or a cursor that is not valid.

Role: `housekeeping-history-shred` with the action `history:shred`, granted on each namespace at its creation.

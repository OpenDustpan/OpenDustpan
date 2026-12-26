## Structure

The bug class is "the server deletes a blob that nobody redacted". The structure that makes it impossible is the unexported type `condemned` in `internal/historyshred`. It holds the blob keys of one redaction, and only one constructor makes it. The function `erase` takes a `condemned` and never a `blob.Key`. The only list that the package reads is `secret.ItemKeyBlobs.Versions`, which returns the blobs of one item key of one namespace.

The constructor refuses the whole redaction when one check fails:

1. The record of the item key is shredded and has the ID that the redaction names. A missing record is accepted only when the item is also missing or is marked redacted: a restore of an older backup can remove both.
2. Each content key has exactly the form of a blob of the item, under the directory of the namespace ID of the record. For a log version the key names that version (`job.ParseArtifactKey`). For a plan it names that plan. For a file set it names the unit and the item (`filesets.BlobKey`). So a key of a state, of a checkpoint or of another log version fails here.
3. Each key blob belongs to the item key ID of the redaction (`secret.ParseItemKeyBlobKey`).
4. No row of another item names one of the keys. This is a second layer. It reads each table that names a blob, the same list as `blobRefs` of the backup.

The second bug class is "a caller names the wrong blobs". A caller cannot name a blob: the store reads the keys in the transaction of the redaction, and refuses a request that has some.

golangci-lint does the rest: the `domain` rule keeps drivers out of `internal/historyshred`, and `exhaustruct` finds a missing field.

## Record of the blobs

- The transaction that marks the item also reads its blob rows: the chunks of a log version, the parts of a plan, or the tar file of a file set. It stores the exact keys in `redactions.blob_keys`, in key order.
- It reads the record of the item key and stores the key of the wrapped key in `redactions.key_blob`. A rewrap of the item key can write one more blob, or stop before it deletes the old one. So each try erases `key_blob` and each blob that `Versions` lists, and lists again before `done`.
- For a file set, the store makes the key from the ID of the namespace, the tool, the stable ID of the unit, the item and the name of the write. So a caller no longer passes it, and `filesets.CheckRedaction` checks only the state of the upload.
- A log can have 65,536 chunks. So a list of redactions never loads the keys. Only the delete and the route of the keys read them.

A late write cannot bring content back:

- A log version is closed before a redaction, and each write of a chunk has its own key. So no write goes to a deleted key.
- Two uploads of one plan part have the same key. An upload that hangs can end after the delete. So a try deletes the parts at once, but `FinishShred` comes at the earliest `blob.UnnamedGracePeriod` (1 hour) after the redaction. Until then the reason is `upload-window`. The last try erases each part again. The sweeps use the same period for a write that is late.
- An upload of a file set that ends after the redaction gets `history.ErrRedacted`, and the vault deletes its own file. Each write has its own key, so it never writes to a deleted key. If the server stops between the two, no row names the file. The sweep of files that no record names deletes it (`cli-driven-remote-execution`, task 2.6c). Its item key is shredded, so nobody can open it.
- A log or a plan can also have a blob that no row names: a chunk that was reserved and never confirmed, or an attempt that lost. It is not in `blob_keys`. The sweep `job.artifact-sweep` deletes it. `done` does not cover it, and the guide says so. Its item key is gone.

A reader that already streams the content when the redaction commits can finish: it holds the opened key. When the store ends the stream early, the reader gets an error and no wrong content. A job that asks for the file set after the commit gets `history.ErrRedacted`.

## One try

1. Read the record and its target `@live`. A target that is done ends the try.
2. Check the stored grant of `housekeeping:history-shred` for the action `history:shred` on the namespace, and take the fence of the namespace. The object is the namespace, because the grant is there and because the unit can be purged while the target is pending.
3. Read the guard. A backup or a restore that runs ends the try. It is a wait and not a failure.
4. `StartShred`: one transaction counts the try, stores the time of the next try and appends the audit entry `started`. If it fails, delete nothing.
5. Build `condemned`. Erase the key blob, and then the content, 8 blobs at a time. Each delete takes a lease with a new holder ID (`blobguard.HoldLease`) and releases it. When the key blob fails, go on with the content.
6. When each erase answered nil, `FinishShred`. Otherwise `NoteShredFailure` with the first reason in the order of the list below. Each one stores its audit entry in the same transaction.

A try that ends in step 2 has one entry with its result and no `started`. It counts as a try. A wait in step 3 does not count. It has an entry only when it changes the reason, so a long backup does not fill the audit log.

A stop between any two steps leaves the target pending with a next time. The next try starts at step 1. A blob that is already gone counts as erased.

The first failure gives a pause of 5 minutes. Each more failure doubles the last pause, up to 24 hours. These reasons always give 5 minutes and do not double: `backup-running`, `restore-running`, and `time-limit` when the try erased at least one blob. So a target never waits behind a backup that runs each night. The reason `upload-window` gives the end of the window.

A log can have 65,536 chunks. At about 100 ms for each blob and 8 at a time, that is about 14 minutes. So a try stores how many of the sorted content keys it erased with no gap, in `erased_count`, and the next try starts there. It still erases the key blobs each time. A plan starts at 0 each time.

The schedule `history.shred` runs every 5 minutes. One run reads the 1,000 targets with the oldest next try, one time, and ends after 15 minutes. When a backup or a restore runs, the run ends, and its step output says so. Two runs can overlap, like a run and a request.

The request that redacts an item also makes one try. It has 10 seconds, and the end of the request does not stop it. A failure changes nothing in the answer but the field `deletion`.

Two instances can try the same redaction at the same time. Both deletes are safe, because a missing blob is no error, and `erased_count` never goes down but in a requeue. `FinishShred` on a target that is done changes nothing and writes no entry. A `FinishShred` from before a restore fails: the swap raises the version of the fence.

After a purge of the unit, the record and its targets stay. The checks of `condemned` need no row of the unit, so the delete still ends.

## Store checks

`blob.Eraser` is a port of its own next to `blob.Store`. `Delete` is never used in its place, because it answers nil for a delete marker.

- S3: send HEAD. Not found with no marker is nil. Not found with a delete marker is `ErrVersionsRemain`, with no DELETE. Found: send DELETE, then HEAD again. Found again is `ErrDeleteRefused`. A version ID or a delete marker in any of these answers is `ErrVersionsRemain`. The status 403 is `ErrDeleteRefused`.
- A server that never sends these headers can hide an old version. `Erase` cannot see it, and the guide says so. `make test-s3` checks the headers on each server that we support, also for a second `Erase` of the same key.
- Directory: remove the file, sync the directory, and check that the file is gone.
- The view of a namespace (`blob.Scoped`) refuses a key outside its directory with `ErrOutOfScope`, before any call to the store.
- A cache in front of a store removes its own copy before and after the call to the store. The cache keeps only state content today. These items must stay out of it, because a cache of another instance would keep its copy.
- The view and the cache return `ErrEraseUnsupported` when the store under them has no `Erase`. That gives the reason `no-erase`.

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
| `upload-window` | `pending` | The blobs are gone. A late upload of a plan can still come. |
| `unreachable` | `pending` | The store does not answer or slows the server down. |
| `backup-running` | `pending` | A backup runs. |
| `restore-running` | `pending` | A restore runs. |
| `time-limit` | `pending` | The try used all its time. |

A redaction has one target for each place. Today a redaction of a log has only `@live`. `@live` can be done while a backup target is still pending. So the API names the field `deletion` for the live blob store only, and never says that each copy is gone.

## Storage limit

This rule is built in `cli-driven-remote-execution`, task 2.8, on `LiveShreds`: the storage limit of a workspace counts the bytes of a tar file until its target `@live` is done.

## Audit and metric

Each entry has the action `history:shred`, the subject `housekeeping:history-shred` and the unit as its object. It holds the redaction ID, the target, the number of the try, the count of the keys and the SHA-256 of the sorted keys, one in each line. The entry of a result adds how many blobs are gone and the reason. No entry holds a blob key. The reason `not-allowed` has the outcome denied.

The metric `dustpan_shred_targets_pending` has the label `reason`.

## Restore

A restore can bring a blob of `@live` back. It copies blobs before the swap. So `RequeueShreds` runs for `@live` in each namespace in two cases:

- A restore that copied blobs ends without a swap. This change adds the call.
- After the swap. `RequeueShreds` sets the target to pending, with no next time, no reason and `erased_count` 0. The count of the tries stays, and the pauses start again at 5 minutes.

After the swap, the server calls `RequeueShreds` for `@live` in each namespace, so the schedule deletes the blob again. The replay of the redactions in the swap covers the kind `file-set` too: it marks the row and shreds its item key. The call after the swap needs #6092. The change that lands second adds the call and the test with a real backup.

## Layers of the security code

| Layer | Hostile input | Test |
| --- | --- | --- |
| Store: a redaction request with keys | a key of another item | `RunRedactor`: "a caller names a blob" |
| Store: the keys of a row | a key outside the namespace, or not a valid key | `RunRedactions`: "stored keys" |
| `condemned` | a record with the key of another namespace, of a state, of a checkpoint, of another log version, of another item key, or of a live item | `TestCondemnedHostile` |
| View of the namespace | a key of another namespace, sent straight to `Scoped.Erase` | `blobtest`: "erase out of scope" |
| Grant at the time of the try | a revoked grant | `TestShredNotAllowed` |
| Lease for each blob | a restore that starts during the delete | `TestShredHoldsOneLeasePerBlob` |
| Adapter | an object that is still there after a delete that answered 204 | `blobtest.RunEraser` |
| Route of the keys | a redaction of another namespace, and a caller with no `namespace:read-audit` | `TestRedactionKeysHostile` |
| Route of the record | a redaction of another namespace, a purged unit, and a caller with no `unit:read`: the same 404 | `TestRedactionRecordHostile` |

## Contract

```go
// package blob
type Eraser interface {
	// Erase returns nil only when the answers of the store then show no
	// object, no old version and no delete marker under key. A missing object
	// is nil.
	Erase(ctx context.Context, key Key) error
}

var (
	ErrVersionsRemain error // an old version or a delete marker remains
	ErrDeleteRefused  error // the object is still there, or the store forbids the delete
	// ErrEraseUnsupported: the store under a view or a cache is not an Eraser
	ErrEraseUnsupported error
)
```

`Erase` also returns `ErrThrottled`, `ErrInvalidKey` and, from the view, `ErrOutOfScope`. `blob.Scoped` implements `Eraser`.

```go
// package history
type ShredReason string // the closed list above; "" for none

type ShredFailure struct {
	At      time.Time
	NextTry time.Time
	ID      RedactionID
	Target  string
	Reason  ShredReason
	Erased  int  // content keys that are gone with no gap, from the first one
	Started bool // false: this call counts the try, but not for a wait
}

type DueShred struct {
	ID        RedactionID
	Namespace namespace.Name
}

type LiveShred struct {
	ID     RedactionID
	Target ShredTarget
}

// RedactionLog
StartShred(ctx context.Context, id RedactionID, target string, next time.Time, e audit.Entry, fence namespace.Fence) (int64, error)
FinishShred(ctx context.Context, id RedactionID, target string, at time.Time, e audit.Entry, fence namespace.Fence) error
NoteShredFailure(ctx context.Context, f ShredFailure, e audit.Entry, fence namespace.Fence) error
DueShreds(ctx context.Context, now time.Time, limit int) ([]DueShred, error)
NamedByAnother(ctx context.Context, r Redaction) ([]blob.Key, error)
LiveShreds(ctx context.Context, items []ItemRef) (map[ItemRef]LiveShred, error)
RedactionKeys(ctx context.Context, ns namespace.Name, id RedactionID, after blob.Key, limit int) ([]blob.Key, error)
```

- `StartShred` returns the number of the try, and `ErrShredDone` for a target that is done.
- `FinishShred` on a target that is done returns nil, changes nothing and writes no entry.
- Each method with a fence returns `ErrRedactionNotFound`, `ErrTargetNotFound` and `namespace.ErrFenced`.
- `NoteShredFailure` returns `ErrInvalidRedaction` for a reason that is not in the list.
- `DueShreds` replaces `ListPendingShreds`. It returns the oldest next try first, then by ID, and no key.
- `LiveShreds` returns the target `@live` of each item that has a redaction, and no key. It takes at most 1,000 items, all of one namespace, and returns `ErrInvalidRedaction` for more.
- `RedactionKeys` returns the content keys and the key blob in key order, after the key `after`. It returns `ErrRedactionNotFound`, also for the ID of another namespace.
- `RequeueShreds` also clears the next time, the reason and `erased_count`.
- `Redaction` gets the field `KeyBlob blob.Key`. `ShredTarget` gets `NextTryAt`, and its `LastError` becomes `Reason ShredReason`.
- `Redactor.Redact` returns `ErrInvalidRedaction` for a request that has `Blobs` or `KeyBlob`.

Schema, in the baseline of each dialect:

| Column | SQLite | PostgreSQL | Rule |
| --- | --- | --- | --- |
| `redactions.key_blob` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | empty for a record that a restore found |
| `redaction_targets.next_try_at_ms` | `INTEGER NOT NULL DEFAULT 0` | `bigint NOT NULL DEFAULT 0` | at least 0 |
| `redaction_targets.erased_count` | `INTEGER NOT NULL DEFAULT 0` | `bigint NOT NULL DEFAULT 0` | at least 0 |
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

  When the state is `done`, the object has only `state` and `doneAt`. Before the first try it has `state` `pending`, `attempts` 0 and no other field.

- `GET /api/dustpan/v1/namespaces/{namespace}/redactions/{redaction_id}` returns the record: the ID, the item, the cause, the reason of the person, the actor, the time, `deletion` and the count of the keys. It needs `namespace:read` on the namespace and `unit:read` on the unit. An unknown ID, a record of another namespace, a purged unit and a missing `unit:read` give the same 404 with the code `redaction.not-found`.

- `GET /api/dustpan/v1/namespaces/{namespace}/redactions/{redaction_id}/keys?cursor=&limit=`. The action is `namespace:read-audit` on the namespace. The limit is 1 to 1,000, and 1,000 by default. The answer has no ETag. It is `{"redactionID", "count", "sha256", "keys", "nextCursor"}`. The status is 404 with the code `redaction.not-found` for an unknown ID and for the ID of another namespace, and 400 for a limit or a cursor that is not valid.

Role: `housekeeping-history-shred` with the action `history:shred`, granted on each namespace at its creation.

## Scenarios and tests

Each test fails on main: there is no delete, no port and no route.

| Scenario | Test |
| --- | --- |
| A redacted log version | the e2e step of task 4.6 |
| A redacted file set | `TestShredFileSet` |
| The store keeps the object | `TestShredStillThere` |
| A bucket with old versions | `blobtest.RunEraser` and `make test-s3` |
| The item key was wrapped again | `TestShredEachKeyVersion` |
| A late upload of a plan part | `TestShredPlanWaitsForLateUpload` |
| A caller names a blob | `RunRedactor`, "a caller names a blob" |
| A changed record | `TestCondemnedHostile` |
| The blob store does not answer | `TestRedactAnswersDeletion` |
| The server stops during a delete | `TestShredStops` |
| Two instances | `TestShredTwoInstances` |
| A backup runs | `TestShredWaitsForBackup` |
| A backup runs each night | `TestShredWaitDoesNotGrow` |
| The unit is purged | `TestShredAfterPurge` |
| A restore that fails | `TestRestoreWithoutSwapRequeues` |
| The audit log cannot be written | `TestShredEntryFails` |
| The state of a file set | `TestRedactionRecord` |
| The keys of another namespace | `TestRedactionKeysHostile` |
| Role of the delete | `RunHousekeeping` |
| A revoked grant | `TestShredNotAllowed` |

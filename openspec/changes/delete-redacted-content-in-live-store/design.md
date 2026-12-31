## Structure

The bug class is "the server deletes a blob that nobody redacted". The structure that makes it impossible is the unexported type `condemned` in `internal/historyshredsvc`. It holds the blob keys of one redaction, and only one constructor makes it. The function `erase` takes a `condemned` and never a `blob.Key`. The only list that the package reads is `secret.ItemKeyBlobs.Versions`, which returns the blobs of one item key of one namespace.

The constructor refuses the whole redaction when one check fails:

1. The record of the item key is shredded and has the ID that the redaction names. A missing record is accepted only when the item is also missing or is marked redacted: a restore of an older backup can remove both.
2. Each content key has exactly the form of a blob of the item, under the directory of the namespace ID of the record. For a log version the key names that version (`job.ParseArtifactKey`). For a plan it names that plan. For a file set it names the unit and the item (`filesets.BlobKey`). So a key of a state, of a checkpoint or of another log version fails here.
3. Each key blob belongs to the item key ID of the redaction (`secret.ParseItemKeyBlobKey`).
4. No row of another item names one of the keys. This is a second layer. It reads each table that names a blob, the same list as `blobRefs` of the backup.

The second bug class is "a caller names the wrong blobs". A caller cannot name a blob: the store reads the keys in the transaction of the redaction, and refuses a request that has some.

golangci-lint does the rest: the `domain` rule keeps drivers out of `internal/historyshredsvc`, and `exhaustruct` finds a missing field.

## Record of the blobs

- The transaction that marks the item also reads its blob rows: the chunks of a log version, the parts of a plan, or the tar file of a file set. It stores the exact keys in `redactions.blob_keys`, in key order.
- It reads the record of the item key and stores the key of the wrapped key in `redactions.key_blobs`. A rewrap of the item key can write one more blob, or stop before it deletes the old one. So each try lists `Versions` and adds each new key to `key_blobs`, in key order, in the transaction of `StartShred`, before it erases one. Later tries erase the stored keys too. So a delete marker cannot hide a key blob from them. A rewrap that ends after the list finds the shred when it reads the record again, and deletes its own blob.
- For a file set, the store makes the key from the ID of the namespace, the tool, the stable ID of the unit, the item and the name of the write. So a caller no longer passes it, and `filesets.CheckRedaction` checks only the state of the upload.
- The same transaction writes the target `@live`, for each kind of item. No code deletes a target row, also when each target is done. A restore of an older backup needs the row: a record with no target deletes nothing.
- The same transaction blocks each read of the item and its item key. From that commit the state is **access removed**. It does not wait for, and does not depend on, a delete try.
- The durable history of the tries is in the redaction rows, not in memory: `redactions.key_blobs` and `redaction_targets.attempts`, `last_try_at_ms`, `next_try_at_ms`, `reason`, `failures`, `erased_count` and `try_id`. A failed try stores its result and its audit entry in one transaction before the server answers or stops. A server restart resumes from these columns. A backup copies them and a restore copies them back; the requeue after a restore keeps the attempts and the last try and clears only the progress that the restored blobs can invalidate. Recording an attempt never changes a target to `done`.
- A log can have 65,536 chunks. So a list of redactions never loads the keys. Only the delete and the route of the keys read them.

A late write cannot bring content back:

- Each write of a log chunk has its own key, so no write goes to a deleted key. A log version is closed before the redaction of a person. The end of a retention period can redact an open version of a job that ended, because its runner is lost. The store takes no new chunk of that job. A write that was already under way can still end, and no row names its blob: the last point of this list covers it.
- Two uploads of one plan part have the same key. An upload that hangs can end after the delete. So the upload of a plan part gets a deadline of `blob.AttemptDeadline` (30 minutes) for its whole body, and today it has none. The deadline is in `putPart` of `pkg/job/recorder.go`, so each caller has it. The handler also sets it as the read deadline of the connection, because a context does not end a blocked read. The job ended before the redaction, so no upload starts after it. A try deletes the parts at once. A plan is `done` only by a try that starts at least `blob.UnnamedGracePeriod` (1 hour) after the redaction, and that try erases each part again. Until then the reason is `upload-window`. The 30 minutes between the two times cover a difference between the clocks.
- An upload of a file set that ends after the redaction gets `history.ErrRedacted`, and the vault deletes its own file. Each write has its own key, so it never writes to a deleted key. If the server stops between the two, no row names the file. The sweep of files that no record names deletes it (`cli-driven-remote-execution`, task 2.6c). Its item key is shredded, so nobody can open it.
- A log or a plan can also have a blob that no row names: a chunk that was reserved and never confirmed, or an attempt that lost. It is not in `blob_keys`. The sweep `job.artifact-sweep` deletes it. `done` does not cover it, and the guide says so. Its item key is gone.

A reader that already streams the content when the redaction commits can finish: it holds the opened key. When the store ends the stream early, the reader gets an error and no wrong content. A job that asks for the file set after the commit gets `history.ErrRedacted`.

## One try

1. Read the record and its target `@live`. A target that is done ends the try.
2. Check the stored grant of `housekeeping:history-shred` for the action `history:shred` on the namespace, and take the fence of the namespace. The object is the namespace, because the grant is there and because the unit can be purged while the target is pending.
3. Read the guard. A backup or a restore that runs ends the try. It is a wait and not a failure.
4. List the blobs of the item key and build `condemned`. A check that fails ends the try.
5. `StartShred`: one transaction counts the try, stores the new key blobs and the time of the next try, and appends the audit entry `started`. It returns the ID of the try and the stored `erased_count` of that transaction. The try uses these values and never the ones of step 1, because a requeue can come between the two. If it fails, delete nothing.
6. Erase the key blobs, and then the content, 8 blobs at a time. Each delete takes a lease with a new holder ID (`blobguard.HoldLease`) and releases it. When a key blob fails, go on with the content. The content progress is stored in `erased_count` only for the sorted content keys that are gone with no gap.
7. Verify the two sets separately, and report `done` only when both verifications pass:
   - **Wrapped key blobs.** List `secret.ItemKeyBlobs.Versions` of the item key and compare it with the stored `key_blobs`. A new blob goes back to step 5, with the ID of this try. That renews the try, with the same number. Every known key blob must be confirmed absent from the live store. A key blob whose delete failed or is still present is not verified.
   - **Content blobs.** Every stored content key in `blob_keys` must be confirmed absent from the live store. A content blob whose delete failed or is still present is not verified.
   When both sets are verified absent, `FinishShred` stores `done` with a time. When either set is not verified, `NoteShredFailure` stores the first reason in the order of the list below. Each one stores its audit entry in the same transaction. A blob that is already gone counts as erased and as verified absent. An attempt, an audit entry or a nil delete answer for one set is never evidence for the other set or for completion.

A try that ends in step 2 or 4 has one entry with its result and no `started`. It counts as a try. A wait in step 3 does not count and writes no entry. For a try that did not start, the store writes its entry only when the stored reason changes, and decides that in the transaction. So a long backup, a repeated `not-allowed` or a repeated refusal does not fill the audit log, and two instances write one entry. A try that started always writes its result entry.

A stop between any two steps leaves the target pending with a next time. The next try starts at step 1. A blob that is already gone counts as erased.

The package `internal/historyshredsvc` holds the rules of this section in four functions on a `history.ShredTarget`: `StartTry`, `FailTry`, `FinishTry` and `Requeue`. Each store reads the row, calls the function and stores the result, in one transaction. So no store and no caller has a rule of its own. The durable state of each target also serves as the retry history across a failure, a server restart and a restore.

The pause comes from `failures`, the number of failures in a row: 5 minutes for the first one, two times that for each more, up to 24 hours. The start of a try stores the pause that a failure would give, and at least 20 minutes (`historyshredsvc.Lease`). It does not change `failures`. A failure adds 1 to it, with these exceptions:

- `backup-running` and `restore-running` give 5 minutes and do not change `failures`. So a target never waits long behind a backup that runs each night. A wait keeps the number of failures that a person's earlier refusals produced.
- `time-limit` gives 5 minutes and sets `failures` to 0 when `erased_count` rose in the try. Without progress it is an ordinary failure: `failures` adds 1 and the pause doubles.
- `upload-window` gives the end of the window and sets `failures` to 0.

A log can have 65,536 chunks. At about 100 ms for each blob and 8 at a time, that is about 14 minutes. So a try stores how many of the sorted content keys it erased with no gap, in `erased_count`, and the next try starts there. It still erases the key blobs each time. A plan starts at 0 each time.

The schedule `history.shred` runs every 5 minutes. One run reads the 1,000 targets with the oldest next try, one time, and ends after 15 minutes. When a backup or a restore runs, the run ends, and its step output says so. Two runs can overlap, because a run can take longer than 5 minutes. A run and a request can overlap too.

The first next try of a target is the time of the redaction. So the order is the order of the due times, and many new redactions do not go before a target that waits for its next try. The end of a retention period can redact 1,000 items every 10 minutes. That is less than the 1,000 targets every 5 minutes of this schedule. A requeue sets the next try to 0, so the targets of a restore go first, one time.

The request of a person that redacts an item also makes one try, in the service and not in `Redactor.Redact`. So it does not wait for the schedule. The end of a retention period makes no try and leaves the delete to the schedule. The try of the request has 10 seconds, and the end of the request does not stop it. When a call to the store is still open at that time, the reason is `unreachable`. When the store answers but not each blob is gone, it is `time-limit`. The same rule holds for the 15 minutes of a run. A failure changes nothing in the answer but the field `deletion`.

A try holds its target for `historyshredsvc.Lease`, which is longer than the longest try of 15 minutes. `StartShred` refuses a new try before the next try is due, with `historyshredsvc.ErrNotDue`. `NoteShredFailure` refuses the failure of a try that did not start in the same way. The run then goes on with the next target and writes no entry. Without this rule, two runs could replace the try of each other without end, and a long log would never store its `erased_count`. When a server stops during a try, the target waits for 20 minutes at most, or for its pause.

The caller keeps these rules, or a long log can lose its progress again:

- It reads the clock of the database for each `StartShred` and each result, not one time for a run. A wrong clock of a server could move the next try far away.
- It writes the result with a time budget of its own, not with the context that ended the try.
- A renewal does not start the time limit of the try again. The try goes on from its place in memory and does not erase the content again.

Two tries can still overlap when one takes longer than the lease, or after a requeue. Both deletes are safe, because a missing blob is no error, and the store never lowers `erased_count` but in a requeue. `FinishShred` on a target that is done changes nothing and writes no entry.

Each `StartShred` gives the try a random ID and stores it in `try_id`. `FinishShred` and `NoteShredFailure` refuse the result of a try with another ID with `historyshredsvc.ErrSuperseded`, and change nothing. A requeue clears the ID, and a result clears it too, so a try stores one result. This stops two errors:

- A try that stalls during a whole restore cannot store `done` or an old `erased_count` after it. The fence and a number are not enough: a restore brings back an old number, so two restores of one backup can give the same one again. A restore that ends without a swap does not raise the fence at all.
- A try cannot store `done` after a later try found one more key blob, which the first try did not erase.

The operation then writes the audit entry of the refused result alone, with the reason `superseded`. So each try has one entry before and one after, and a renewed try has one more before for each renewal. `superseded` is only in the audit entry and never in the target.

After a purge of the unit, the record and its targets stay. The checks of `condemned` need no row of the unit, so the delete still ends.

## Store checks

`blob.Eraser` is a port of its own next to `blob.Store`. `Delete` is never used in its place, because it answers nil for a delete marker.

- S3: send HEAD. Not found with no marker is nil. Not found with a delete marker is `ErrVersionsRemain`, with no DELETE. Found: send DELETE, also when the object has a version ID, then HEAD again. Found again is `ErrDeleteRefused`. A version ID or a delete marker in any of these answers is `ErrVersionsRemain`. The status 403 is `ErrDeleteRefused`.
- An S3 answer that does not carry the version header needed to decide (`x-amz-version-id` on HEAD or DELETE, and `x-amz-delete-marker` on a not-found answer) is `ErrEraseUnsupported`, never nil. The adapter cannot confirm that no old version remains, so the target stays pending with `no-erase` and is never reported `done`.
- The supported S3-compatible servers are RustFS 1.x for `make test-s3` (ADR 31 decision 8) and AWS S3 for manual runs. Both send these headers. `make test-s3` asserts them on the first and on a second `Erase` of one key, so a server that omits them fails the suite and is not accepted for a confirmed delete. `blobtest.RunEraser` covers the missing-header answer, the 204-keeps-object answer, a delete marker and a 403 with a fake S3 server.
- Directory: remove the file, sync the directory, and check that the file is gone.
- The view of a namespace (`blob.Scoped`) refuses a key outside its directory with `ErrOutOfScope`, before any call to the store.
- A cache in front of a store removes its own copy before and after the call to the store. The cache keeps only state content today. These items must stay out of it, because a cache of another instance would keep its copy.
- The view and the cache return `ErrEraseUnsupported` when the store under them has no `Erase`. That gives the reason `no-erase`.

## States and reasons

The states are `pending`, `done` and `refused`. `refused` is a pending target that needs a person. The server still tries it, with the same pauses.

The API and the guide show three facts apart:

- **Access removed** is true from the transaction that stores the redaction. Each read of the item and of its key fails from then on. It is true while the deletion is pending, while it is refused and after it is done. No delete state can make an item readable again.
- **Deletion pending** is shown while the `@live` target state is `pending` or `refused`. The answer also gives the reason and, when one exists, `nextTryAt`. `refused` means the deletion still needs a person. A recorded attempt, a failed erase or an audit entry keeps this label and never changes it to done.
- **Deleted from live storage** is shown only when the `@live` target state is `done`. It means the last try verified both sets separately: no wrapped-key blob and no content blob remain in the live store. It says nothing about a backup, a copy outside the live store or an old object version that the store reported.

Backup copies keep their own state and retention. A live try, a live `done` state and a live audit entry never state or imply that a backup copy was erased. A redaction has one target for each place. Today a redaction of a log has only `@live`. `@live` can be done while a backup target is still pending. So the API names the field `deletion` for the live blob store only, and never says that each copy is gone.

The list of reasons is closed, in this order of precedence. The table has a CHECK for it.

| Reason | State | Meaning |
| --- | --- | --- |
| `invalid-record` | `refused` | A check of `condemned` failed. |
| `no-keys` | `refused` | The record names no blob. |
| `no-erase` | `refused` | The blob store or server cannot confirm a delete. |
| `delete-refused` | `refused` | The object is still there after the delete, or the store forbids it. |
| `old-versions-remain` | `refused` | The bucket keeps an old version or a delete marker. |
| `still-used` | `refused` | A row of another item names the blob. |
| `not-allowed` | `pending` | The principal has no grant on the namespace. |
| `unreachable` | `pending` | The store does not answer or slows the server down. |
| `backup-running` | `pending` | A backup runs. |
| `restore-running` | `pending` | A restore runs. |
| `time-limit` | `pending` | The try used all its time, and the store answered. |
| `upload-window` | `pending` | Each erase answered nil. A late upload of a plan can still come. |

## Storage limit

This rule is built in `cli-driven-remote-execution`, task 2.8, on `LiveShreds`: the storage limit of a workspace counts the bytes of a tar file until its target `@live` is done.

## Audit and metric

Each entry has the action `history:shred`, the subject `housekeeping:history-shred` and the namespace as its object, because a purged unit has no name. It holds the tool and the stable ID of the unit, the redaction ID, the redaction reason (`Redaction.Reason`, up to 1,000 characters; empty for cause `restore`, whose ledger has no reason), the target, the number of the try, the count of the keys and the SHA-256 of the sorted keys, one in each line. The entry of a result adds how many content blobs are gone and the shred reason from the table above. No entry holds a blob key. The reason `not-allowed` has the outcome denied. A repeated unstarted try with the same reason stores no new entry; a started try always stores its result entry. The audit entry records why a try happened and what it found; it never records that a blob was deleted.

The metric `dustpan_shred_targets_pending` counts each target whose state is not `done` and has the labels `state` (`pending` or `refused`) and `reason`. So a namespace that waits for a grant (`pending`, `not-allowed`) is distinct from a target that needs a person (`refused`, for example `delete-refused`).

## Restore

A restore can bring a blob of `@live` back, because it copies blobs before the swap. A requeue sets each target `@live` to `pending`, and clears the ID of its try, the next time, the reason, `failures` and `erased_count`. The count of the tries and the time of the last try stay, and the known `key_blobs` stay. A requeue clears only the progress that restored blobs can invalidate; the retry history stays. There are two cases:

- **The restore ends without a swap.** When the restore copied at least one blob into the live store, the store requeues the targets in the transaction that ends the row of the restore: `FinishRestore` with a failure, and `FailEndedRestores` for a server that stopped. So no stop can come between the two. A restore that failed before copying any blob requeues nothing: no blob came back, and a requeue would reopen the upload window of plans and redo verified deletes for no new copy. This change adds it. The audit entry of the end of the restore gets the count of the requeued targets.
- **After the swap.** The server calls `RequeueShreds` for `@live` in each namespace. The replay of the redactions covers the kind `file-set` too: it marks the row and shreds its item key. This case needs #6092. The change that lands second adds the call and the test with a real backup.

## Layers of the security code

| Layer | Hostile input | Test |
| --- | --- | --- |
| Store: a redaction request with keys | a key of another item | `RunRedactor`: "a caller names a blob" |
| Store: the keys of a row | a key outside the namespace, or not a valid key | `RunRedactions`: "stored keys" |
| Requeue | a try from before a restore that ends after it, with `FinishShred` and with `NoteShredFailure`, also after a second restore of the same backup | `RunRedactions`: "the result of a try from before a requeue is refused" and "a requeue before the start" |
| Later try | a try that ends after a later try found one more key blob | `RunRedactions`: "the result of a try from before another try is refused" |
| Long try | another run looks at the target while a try runs | `RunRedactions`: "no other try starts while one runs" |
| Order | more new targets than one read returns, and one target that waits for its next try | `RunRedactions`: "a retry gets its turn before many new redactions" |
| Audit chain | tries on many records of one namespace at the same time | `RunRedactions`: "tries on many records at the same time store each entry" |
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
	// ErrEraseUnsupported: the store under a view or a cache is not an Eraser,
	// or the server's answer cannot confirm that no version remains
	ErrEraseUnsupported error
)
```

`Erase` also returns `ErrThrottled`, `ErrInvalidKey` and, from the view, `ErrOutOfScope`. `blob.Scoped` implements `Eraser`.

```go
// package internal/historyshredsvc. RedactionID, ShredTarget and Redaction are of the
// package history, and so are LiveShred, ShredFacts, RedactionKeyPage and RedactionLog.
type Reason string // the closed list above; "" for none

type Failure struct {
	At         time.Time
	NextTry    time.Time // the end of the window for upload-window, else zero
	ID         RedactionID
	Target     string
	Reason     Reason
	Erased     int   // content keys that are gone with no gap; never lowers the stored value
	TryID      TryID // of the StartShred of this try; empty when Started is false
	Started    bool  // false: this call counts the try, but not for a wait
}

type Due struct {
	ID        RedactionID
	Namespace namespace.Name
}

type LiveShred struct {
	ID     RedactionID
	Target ShredTarget
}

type Start struct {
	At       time.Time
	ID       RedactionID
	Target   string
	KeyBlobs []blob.Key // added to the record
	TryID    TryID // empty for a new try, the ID of the current try to renew it
}

// Try holds the values of the transaction of StartShred.
type Try struct {
	Number     int
	ID         TryID
	Erased     int // the try starts at this content key, or at 0 when there are fewer keys
}

// ShredFacts is what the checks of the delete read, in one transaction.
type ShredFacts struct {
	Key            secret.ItemKey // zero when the record is missing
	KeyFound       bool
	ItemReadable   bool       // the row of the item exists and is not redacted
	NamedByAnother []blob.Key // the keys that a row of another item names
}

type RedactionKeyPage struct {
	Keys     []blob.Key // content keys, in key order
	KeyBlobs []blob.Key // each known blob of the wrapped item key
	Count    int64      // of all content keys
	SHA256   [32]byte   // of all content keys, one in each line
}

type Finish struct {
	At         time.Time
	ID         RedactionID
	Target     string
	TryID      TryID // of the StartShred of this try
}

// Log: the tries. RequeueShreds moves to it from RedactionLog.
StartShred(ctx context.Context, s Start, e audit.Entry, fence namespace.Fence) (Try, error)
FinishShred(ctx context.Context, f Finish, e audit.Entry, fence namespace.Fence) error
NoteShredFailure(ctx context.Context, f Failure, e audit.Entry, fence namespace.Fence) error
DueShreds(ctx context.Context, target string, now time.Time, limit int) ([]Due, error)

// RedactionLog
ShredFacts(ctx context.Context, r Redaction) (ShredFacts, error)
ReadRedaction(ctx context.Context, ns namespace.Name, id RedactionID) (Redaction, error)
LiveShreds(ctx context.Context, items []ItemRef) (map[ItemRef]LiveShred, error)
RedactionKeys(ctx context.Context, ns namespace.Name, id RedactionID, after blob.Key, limit int) (RedactionKeyPage, error)
```

- `StartShred` returns the number of the try and the stored values of its transaction, `historyshredsvc.ErrDone` for a target that is done, and `historyshredsvc.ErrNotDue` for a new try before the time of the next one. It adds each key of `KeyBlobs` to the record.
- `FinishShred` and `NoteShredFailure` return `historyshredsvc.ErrSuperseded` for a try that is not the current one. For a target that is done they return nil.
- `NoteShredFailure` with `Started` false and a wait writes the entry only when the reason changes. For any other call it always writes it.
- `ReadRedaction` is `GetRedaction` without the keys. The routes use it.
- `FinishShred` on a target that is done returns nil, changes nothing and writes no entry.
- Each method with a fence returns `ErrRedactionNotFound`, `ErrTargetNotFound` and `namespace.ErrFenced`.
- `NoteShredFailure` returns `ErrInvalidRedaction` for a reason that is not in the list.
- `DueShreds` replaces `ListPendingShreds`. It returns the redactions whose target of that name is due, the oldest next try first, then by ID, and no key.
- `LiveShreds` returns the target `@live` of each item that has a redaction, and no key. It takes at most 1,000 items, all of one namespace, and returns `ErrInvalidRedaction` for more.
- `RedactionKeys` returns a page of the content keys after the key `after`. The redaction stores their count and hash, so a list and the record need no key. It returns `ErrRedactionNotFound`, also for the ID of another namespace.
- `RequeueShreds` also clears the ID of the try, the next time, the reason, `failures` and `erased_count`.
- `Redaction` gets the field `KeyBlobs []blob.Key`. `ShredTarget` gets `NextTryAt`, `Reason`, `Failures`, `Erased` and `TryID`. The reason and the ID are text in this public type, because their types are in `internal/historyshredsvc`. The port and its types stay there until a port that the public SDK reaches needs them. Its `LastError` stays for the target of a tombstone, which uses the same type.
- `Redactor.Redact` returns `ErrInvalidRedaction` for a request that has `Blobs` or `KeyBlobs`.

Schema, in the baseline of each dialect:

| Column | SQLite | PostgreSQL | Rule |
| --- | --- | --- | --- |
| `redactions.key_blobs` | `TEXT NOT NULL DEFAULT '[]'` | `text NOT NULL DEFAULT '[]'` | a JSON array of strings, like `blob_keys` |
| `redactions.key_count` | `INTEGER NOT NULL DEFAULT 0` | `bigint NOT NULL DEFAULT 0` | at least 0; computed from `blob_keys` in the redaction transaction |
| `redactions.keys_sha256` | `BLOB NOT NULL DEFAULT X'e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855'` | `bytea NOT NULL DEFAULT '\xe3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855'::bytea` | 32 bytes; SHA-256 of the sorted content keys, one per line; the default is the SHA-256 of the empty list |
| `redaction_targets.try_id` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | the current try, or empty |
| `redaction_targets.failures` | `INTEGER NOT NULL DEFAULT 0` | `bigint NOT NULL DEFAULT 0` | at least 0 |
| `redaction_targets.next_try_at_ms` | `INTEGER NOT NULL DEFAULT 0` | `bigint NOT NULL DEFAULT 0` | at least 0 |
| `redaction_targets.erased_count` | `INTEGER NOT NULL DEFAULT 0` | `bigint NOT NULL DEFAULT 0` | at least 0 |
| `redaction_targets.reason` | `TEXT NOT NULL DEFAULT ''` | `text NOT NULL DEFAULT ''` | replaces `last_error`; empty or one of the list |

The redaction transaction computes `key_count` and `keys_sha256` from the same `blob_keys` it stores, so a caller never supplies them. There is no backfill migration: no tag has shipped, so the baseline adds the columns. The default is the SHA-256 of the empty key list, so an insert that omits them stores the correct value for zero keys; a fixture that inserts keys directly writes all three columns together. A restore copies all three columns.

An index on `redaction_targets (ref, state, next_try_at_ms, redaction_id)` serves `DueShreds` over the pending rows and also lets a requeue seek the targets of one name, including the rows that were done. Each column that `ShredFacts` compares with the keys has an index, because a log can have 65,536 keys.

API:

- The redacted log version and the redacted plan of a job, and the answer of `POST .../jobs/{job_id}/log-redactions`, get two fields. The action to read them is `job:read`. The redaction and its `redactionID` mean **access removed**; they are present before any delete try. The `deletion` object is the state of `@live` only.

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

  When the state is `done`, the object has only `state` and `doneAt`, and the item shows **deleted from live storage**. Before the first try it has `state` `pending`, `attempts` 0 and no other field. `pending` and `refused` both show **deletion pending** with the reason; they never show **deleted from live storage**. None of these fields or labels states that a backup copy was erased.

- `GET /api/dustpan/v1/namespaces/{namespace}/redactions/{redaction_id}` returns the record. `targets` has one row for each target, with `@live` first. The field `deletion` of a job is that first row without its name.

```json
{
  "id": "rdx-…",
  "tool": "opentofu",
  "unitID": "…",
  "kind": "file-set",
  "itemID": "…",
  "cause": "request",
  "reason": "a password in terraform.tfvars",
  "by": "principal:…",
  "at": "2026-12-26T12:00:00Z",
  "keyCount": 1,
  "targets": [
    {"target": "@live", "state": "refused", "reason": "old-versions-remain", "attempts": 1, "lastTryAt": "2026-12-26T12:00:01Z", "nextTryAt": "2026-12-26T12:05:01Z"}
  ]
}
```

  It needs `namespace:read` on the namespace and `unit:read` on the unit. The handler finds the unit by its stable ID, live or soft-deleted. The resolvers of today find a live unit only, so it needs its own. An unknown ID, a record of another namespace, a purged unit and a missing `unit:read` give the same 404 with the code `redaction.not-found`. So after a purge nobody can read the record. The audit log and the metric still show the state, and the guide says so.

- `GET /api/dustpan/v1/namespaces/{namespace}/redactions/{redaction_id}/keys?cursor=&limit=`. The action is `namespace:read-audit` on the namespace. The limit is 1 to 1,000, and 1,000 by default. The answer has no ETag. It is `{"redactionID", "count", "sha256", "keys", "keyBlobs", "nextCursor"}`. `keyBlobs` is on the first page only. A page stops before it would pass 256 KiB of key bytes (the JSON-encoded length of `keys` plus `keyBlobs`), even when that returns fewer than `limit` keys, and `nextCursor` is the first key not returned. Each key is at most 512 bytes (`blob.ParseKey`), so the page is bounded both by count and bytes. The status is 404 with the code `redaction.not-found` for an unknown ID and for the ID of another namespace, and 400 for a limit or a cursor that is not valid.

The reference page of the redactions gives the effective value of each time: 1 hour until a plan can be `done`, 30 minutes for the upload of a plan part, and the pauses from 5 minutes to 24 hours. They are constants and not settings.

Role: `housekeeping-history-shred` with the action `history:shred`, granted on each namespace at its creation. The catalog of the code rules names this grant.

How a namespace that exists already gets the grant: there is none today. No version is tagged, and ADR 370 decision 4 says "No installation exists, so the change edits the baseline and writes no migration". So each installation that has this change makes each namespace with the grant. If a tag comes before this change, the change needs a migration that writes the grant for each namespace, with the server as its creator and an audit entry. A namespace whose grant is missing shows the reason `not-allowed`, and the guide names the command that adds it.

## Scenarios and tests

Each test fails on main: there is no delete, no port and no route.

| Scenario | Test |
| --- | --- |
| A redacted log version | the e2e step of task 4.6 |
| A redacted file set | `TestShredFileSet` |
| Access removed while the blob store does not answer | `TestRedactAnswersDeletion` |
| A recorded try is not a deletion | `TestShredStops` and `TestShredStillThere` |
| Wrapped key and content verified separately | `TestShredVerifiesBothSets` |
| Live done with a backup copy still pending | `TestShredLiveDoneBackupPending` |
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
| New namespace | `RunHousekeeping` |
| Revoked grant stays revoked | `RunHousekeeping` |
| A try from before the restore | `RunRedactions`, "the result of a try from before a requeue is refused" and "a requeue before the start" |
| The record of a soft-deleted unit | `TestRedactionRecord` |
| The record with no permission | `TestRedactionRecordHostile` |

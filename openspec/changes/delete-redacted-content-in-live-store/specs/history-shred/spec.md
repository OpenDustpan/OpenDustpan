## ADDED Requirements

### Requirement: A redaction deletes the content from the live blob store

After a redaction commits, the server SHALL block each read of the item and of its item key at once, before any delete try runs. This is **access removed**, and it SHALL NOT depend on the state of the delete. The server SHALL delete each blob of the wrapped item key and each content blob of the item from the live blob store. It SHALL verify the removal of the live wrapped-key blobs and the live content blobs separately. It SHALL report `done` (shown as **deleted from live storage**) only when both verifications show no object, no old version and no delete marker for each of these keys. It SHALL report a plan as `done` at the earliest 1 hour after its redaction. It SHALL show **deletion pending** while the live target state is `pending` or `refused`. A recorded try, an audit entry or a failed erase SHALL NOT change the state to `done`. The server SHALL NOT state or imply that a backup copy was erased.

#### Scenario: A redacted log version
- **WHEN** an administrator redacts a log version and the blob store works
- **THEN** the blob store holds neither a chunk of that version nor its wrapped item key, and the version shows `deletion.state` `done` with a time

#### Scenario: A redacted file set
- **WHEN** the server redacts a file set
- **THEN** the blob store holds neither its tar file nor its wrapped item key, and its manifest stays in the record

#### Scenario: Reads are blocked before any delete
- **WHEN** an administrator redacts a log version while the blob store does not answer
- **THEN** each read of the log version fails at once, the redaction exists, `deletion.state` is `pending` with the reason `unreachable`, the person sees access removed and deletion pending, and the state is not `done`

#### Scenario: A recorded try is not a deletion
- **WHEN** a try stores a failure or erases only one of the wrapped-key set and the content set
- **THEN** the state stays `pending` or `refused` with reason, the person still sees deletion pending, and the state is not `done`

#### Scenario: Wrapped keys and content are verified separately
- **WHEN** the wrapped-key blobs are verified absent but a content blob remains, or the content blobs are verified absent but a wrapped-key blob remains
- **THEN** the state is not `done`

#### Scenario: Both sets are verified absent
- **WHEN** the wrapped-key blobs and the content blobs are both verified absent
- **THEN** the state is `done` with a time

#### Scenario: A backup copy remains
- **WHEN** the live target is `done` while a backup copy remains or a backup target is still pending
- **THEN** the live state is shown as deleted from live storage, the backup target keeps its own state, and the answer does not state or imply that the backup copy was erased

#### Scenario: The store keeps the object
- **WHEN** the blob store answers a delete with success and still has the object
- **THEN** the state is `refused` with the reason `delete-refused`, and never `done`

#### Scenario: A bucket with old versions
- **WHEN** the bucket keeps old object versions
- **THEN** the state is `refused` with the reason `old-versions-remain`

#### Scenario: The server cannot confirm an old version
- **WHEN** the blob store answer does not carry the version headers needed to confirm the delete
- **THEN** the state is `refused` with the reason `no-erase`, and never `done`

#### Scenario: The item key was wrapped again
- **WHEN** a second blob of the wrapped item key is written after the redaction
- **THEN** the server deletes both blobs and verifies both absent before it reports `done`

#### Scenario: A late upload of a plan part
- **WHEN** an upload of a plan part ends after the server deleted the part, and less than 1 hour after the redaction
- **THEN** the state is `pending` with the reason `upload-window`, shown as deletion pending, and a later try deletes the part again

### Requirement: The server deletes only what the redaction names

The store SHALL read the blob keys of the item in the transaction of the redaction, and SHALL refuse a request that names a blob. The server SHALL delete no blob when a stored key is outside the namespace of the redaction, belongs to another item key, or is named by another item.

#### Scenario: A caller names a blob
- **WHEN** a caller of the port redacts an item and names a blob
- **THEN** the store answers `ErrInvalidRedaction` and changes nothing

#### Scenario: A changed record
- **WHEN** a stored redaction names a blob of another namespace, of a state or of another log version
- **THEN** the server deletes no blob, and the state is `refused` with the reason `invalid-record`

### Requirement: A failed delete is tried again

The server SHALL keep a target pending until both the wrapped-key blobs and the content blobs are verified gone. It SHALL keep a durable retry history (attempts, last try, next try, reason, failures, progress and known key blobs) across failures, server restarts and restores. It SHALL count failures in a row: the first failure SHALL give a pause of 5 minutes, and each later failure SHALL double that pause, up to 24 hours. A wait for a backup or a restore SHALL give 5 minutes and SHALL NOT change the count of failures. A try that reached its time limit with progress (`erased_count` rose) SHALL give 5 minutes and reset the count to 0; a try that reached its time limit without progress is an ordinary failure and SHALL grow the pause. A try with `upload-window` SHALL wait for the end of the hour and reset the count to 0. A failed delete SHALL NOT make the redaction fail.

#### Scenario: The blob store does not answer
- **WHEN** an administrator redacts a log version and the blob store does not answer
- **THEN** the redaction answers 200 with `deletion.state` `pending`, the reason `unreachable` and the time of the next try

#### Scenario: The server stops during a delete
- **WHEN** the server stops after it deleted the wrapped item key and before it deleted the content
- **THEN** the stored history keeps the attempts, last try, next try, reason and progress, and a later try deletes the content and reports `done`

#### Scenario: The server restarts after a failure
- **WHEN** a try fails, stores its reason and next try, and the server restarts
- **THEN** the stored reason, attempts and next try remain, and the next try runs no earlier than the stored next try

#### Scenario: Two instances
- **WHEN** two instances try the same redaction at the same time
- **THEN** the state is `done` one time, with one audit entry for the end

#### Scenario: A backup runs
- **WHEN** a person redacts a log version while a backup or a restore runs
- **THEN** the server deletes no blob, and the reason is `backup-running` or `restore-running`

#### Scenario: A backup runs each night
- **WHEN** a target meets a running backup after earlier failures
- **THEN** the server tries again after 5 minutes, the count of failures stays as it was, and the pause does not double

#### Scenario: A time limit with no progress
- **WHEN** a try reaches its time limit and `erased_count` did not rise
- **THEN** the server counts an ordinary failure, adds one to the failure count and grows the pause

#### Scenario: The unit is purged
- **WHEN** the unit is purged while the target is pending
- **THEN** a later try still deletes the blobs and reports `done`

#### Scenario: A restore that fails
- **WHEN** a restore copied blobs to the live blob store and then ends without a swap
- **THEN** the server sets the target of each redaction to `pending`, keeps its count of tries and last try, clears its progress, and deletes the blobs again

#### Scenario: A restore that failed before copying blobs
- **WHEN** a restore ends without a swap before it copied any blob
- **THEN** the server does not requeue a target and leaves a done target `done`

#### Scenario: A try from before the restore
- **WHEN** a try started before such a restore and ends after it
- **THEN** the server stores no result of that try, and the target stays `pending`

### Requirement: Each try has its record

A try that reaches a delete SHALL append an audit entry before the first delete and one with the result after it, in the same transaction as its stored try state. A try that ends before any delete SHALL append one entry with its result. A wait for a backup or a restore SHALL write no entry. A repeated unstarted try with the same reason SHALL update the stored try state without another entry. When the entry before a delete cannot be stored, the server SHALL delete nothing. Each entry SHALL hold the redaction reason, the redaction ID, the number of the try, the count and the SHA-256 of the keys, and no blob key. The result entry SHALL add how many content blobs are gone and the shred reason. The audit entry SHALL NOT be evidence that a blob was deleted.

#### Scenario: The audit log cannot be written
- **WHEN** the entry before a delete cannot be stored
- **THEN** no blob is deleted, and the target stays pending

#### Scenario: A repeated wait or refusal
- **WHEN** a second try that does not start ends with the same reason as the stored one
- **THEN** the target stores the second try's next try and counts and writes no second entry

#### Scenario: The entry names why the redaction happened
- **WHEN** a try writes an audit entry for a redaction with the reason "a password in terraform.tfvars"
- **THEN** the entry holds that redaction reason, the try number, the key count and the key hash, and no blob key

### Requirement: A reader can see the state and the keys

The API SHALL show the state of the delete with its reason to a caller with `job:read`, and in the redaction record to a caller with `unit:read`. It SHALL show access removed for each redacted item, deletion pending for a target state `pending` or `refused`, and deleted from live storage only for a target state `done`. It SHALL NOT use deleted or erased for an attempt, and SHALL NOT say that a backup copy was erased. It SHALL give the blob keys of a redaction, page by page, to a caller with `namespace:read-audit`. A key page SHALL hold at most 1,000 keys and SHALL stop at a 256 KiB key-byte budget.

#### Scenario: The state of a file set
- **WHEN** a caller with `unit:read` reads the redaction record of a file set
- **THEN** the answer has `deletion` with the state and the reason

#### Scenario: The three labels stay distinct while deletion is pending
- **WHEN** a redaction exists and its live target state is `pending` or `refused`
- **THEN** the answer shows access removed and deletion pending, and not deleted from live storage

#### Scenario: The three labels stay distinct after deletion
- **WHEN** the live target state is `done`
- **THEN** the answer shows access removed and deleted from live storage, and does not state that a backup copy was erased

#### Scenario: The record of a soft-deleted unit
- **WHEN** a caller with `unit:read` reads the redaction record of a soft-deleted unit
- **THEN** the answer has the record

#### Scenario: The record with no permission
- **WHEN** a caller with no `unit:read` reads the record, or the unit is purged
- **THEN** the server answers 404 with the code `redaction.not-found`

#### Scenario: The keys of another namespace
- **WHEN** a caller asks for the keys of a redaction of another namespace
- **THEN** the server answers 404 with the code `redaction.not-found`

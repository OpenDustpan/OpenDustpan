## ADDED Requirements

### Requirement: A redaction deletes the content from the live blob store

After a redaction of a stored plan, a job log version or a file set, the server SHALL delete each blob of the wrapped item key and each content blob of the item from the live blob store. It SHALL report `done` only when the answers of the blob store show no object, no old version and no delete marker for each of these keys. It SHALL report a plan as `done` at the earliest 1 hour after its redaction.

#### Scenario: A redacted log version
- **WHEN** an administrator redacts a log version and the blob store works
- **THEN** the blob store holds neither a chunk of that version nor its wrapped item key, and the version shows `deletion.state` `done` with a time

#### Scenario: A redacted file set
- **WHEN** the server redacts a file set
- **THEN** the blob store holds neither its tar file nor its wrapped item key, and its manifest stays in the record

#### Scenario: The store keeps the object
- **WHEN** the blob store answers a delete with success and still has the object
- **THEN** the state is `refused` with the reason `delete-refused`, and never `done`

#### Scenario: A bucket with old versions
- **WHEN** the bucket keeps old object versions
- **THEN** the state is `refused` with the reason `old-versions-remain`

#### Scenario: The item key was wrapped again
- **WHEN** a second blob of the wrapped item key is written after the redaction
- **THEN** the server deletes both blobs before it reports `done`

#### Scenario: A late upload of a plan part
- **WHEN** an upload of a plan part ends after the server deleted the part, and less than 1 hour after the redaction
- **THEN** the state is `pending` with the reason `upload-window`, and a later try deletes the part again

### Requirement: The server deletes only what the redaction names

The store SHALL read the blob keys of the item in the transaction of the redaction, and SHALL refuse a request that names a blob. The server SHALL delete no blob when a stored key is outside the namespace of the redaction, belongs to another item key, or is named by another item.

#### Scenario: A caller names a blob
- **WHEN** a caller of the port redacts an item and names a blob
- **THEN** the store answers `ErrInvalidRedaction` and changes nothing

#### Scenario: A changed record
- **WHEN** a stored redaction names a blob of another namespace, of a state or of another log version
- **THEN** the server deletes no blob, and the state is `refused` with the reason `invalid-record`

### Requirement: A failed delete is tried again

The server SHALL keep a target pending until each blob is gone. It SHALL try again after 5 minutes and double the pause after each failure, up to 24 hours. A wait for a backup or a restore, and a try that reached its time limit with progress, SHALL give 5 minutes. A plan SHALL wait for the end of its hour. A failed delete SHALL NOT make the redaction fail.

#### Scenario: The blob store does not answer
- **WHEN** an administrator redacts a log version and the blob store does not answer
- **THEN** the redaction answers 200 with `deletion.state` `pending`, the reason `unreachable` and the time of the next try

#### Scenario: The server stops during a delete
- **WHEN** the server stops after it deleted the wrapped item key and before it deleted the content
- **THEN** a later try deletes the content and reports `done`

#### Scenario: Two instances
- **WHEN** two instances try the same redaction at the same time
- **THEN** the state is `done` one time, with one audit entry for the end

#### Scenario: A backup runs
- **WHEN** a person redacts a log version while a backup or a restore runs
- **THEN** the server deletes no blob, and the reason is `backup-running` or `restore-running`

#### Scenario: A backup runs each night
- **WHEN** a target meets a running backup
- **THEN** the server tries again after 5 minutes, and the pause does not double

#### Scenario: The unit is purged
- **WHEN** the unit is purged while the target is pending
- **THEN** a later try still deletes the blobs and reports `done`

#### Scenario: A restore that fails
- **WHEN** a restore copied blobs to the live blob store and then ends without a swap
- **THEN** the server sets the target of each redaction to `pending` and deletes the blobs again

#### Scenario: A try from before the restore
- **WHEN** a try started before such a restore and ends after it
- **THEN** the server stores no result of that try, and the target stays `pending`

### Requirement: Each try has its record

The server SHALL append an audit entry before the first delete of a try and one with the result after it. When the first entry cannot be stored, it SHALL delete nothing. The entries SHALL hold the redaction ID, the number of the try, the count and the SHA-256 of the keys, and no blob key.

#### Scenario: The audit log cannot be written
- **WHEN** the entry before a delete cannot be stored
- **THEN** no blob is deleted, and the target stays pending

### Requirement: A reader can see the state and the keys

The API SHALL show the state of the delete with its reason to a caller with `job:read`, and in the redaction record to a caller with `unit:read`. It SHALL give the blob keys of a redaction, page by page, to a caller with `namespace:read-audit`.

#### Scenario: The state of a file set
- **WHEN** a caller with `unit:read` reads the redaction record of a file set
- **THEN** the answer has `deletion` with the state and the reason

#### Scenario: The record of a soft-deleted unit
- **WHEN** a caller with `unit:read` reads the redaction record of a soft-deleted unit
- **THEN** the answer has the record

#### Scenario: The record with no permission
- **WHEN** a caller with no `unit:read` reads the record, or the unit is purged
- **THEN** the server answers 404 with the code `redaction.not-found`

#### Scenario: The keys of another namespace
- **WHEN** a caller asks for the keys of a redaction of another namespace
- **THEN** the server answers 404 with the code `redaction.not-found`

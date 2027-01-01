# backup Specification

## Purpose
This capability covers registry files in backups: each published release file is copied once under its SHA-256 content key, staged uploads are skipped, and a missing file stops the backup with a named error. It stops at file copies; the rest of backup and restore stays outside.

## Requirements

### Requirement: copy-registry-release-files

When a namespace backup includes a registry release, the server SHALL copy each release file named by its SHA-256 content key into the backup.

#### Scenario: Backup names each release file
- **WHEN** a namespace backup includes a registry release with files
- **THEN** the backup holds one entry for each unique release file with its SHA-256 content key.

#### Scenario: Shared content key stored once
- **WHEN** two releases name the same SHA-256 content key
- **THEN** the backup holds one entry and one stored copy for the shared SHA-256 key.

### Requirement: copy-published-only

Where registry storage is backed up, the server SHALL copy only files named by published releases.

#### Scenario: Staged upload skipped
- **WHEN** a namespace holds a staged upload with no published release
- **THEN** the backup holds no entry for the staged file and the restore recreates no staged file.

### Requirement: backup-missing-file

When a backup finds a published release that names a SHA-256 key with no file, the server SHALL stop the backup with an error that names the release and version.

#### Scenario: Missing key stops backup
- **WHEN** a published release names a SHA-256 key with no file in the blob store
- **THEN** the backup stops with an error that names the release, the version, and the missing SHA-256 key.

### Requirement: backup-stop-unreadable-file

When a backup cannot read a registry release file from the blob store, the server SHALL stop the backup with an error that names the release and version.

#### Scenario: Unreadable file stops backup
- **WHEN** a registry release file cannot be read from the blob store
- **THEN** the backup stops with an error that names the release and version.

### Requirement: backup-collector-inputs

When the registry file collector starts with an empty namespace ID or reads an empty file hash, the server SHALL stop with an error that names the bad input.

#### Scenario: Empty namespace ID rejected
- **WHEN** the collector starts with an empty namespace ID
- **THEN** the collector returns an error that names the namespace ID.

#### Scenario: Empty hash rejected
- **WHEN** a release row holds an empty file hash
- **THEN** the backup stops with an error that names the release and version.

### Requirement: backup-snapshot

When a namespace backup runs, the server SHALL read registry rows and the file list from one snapshot of the namespace.

#### Scenario: Stable set on SQLite
- **WHEN** a release is published while a namespace backup runs on SQLite
- **THEN** the backup holds the rows and the files from the same point in time.

#### Scenario: Stable set on PostgreSQL
- **WHEN** a release is published while a namespace backup runs on PostgreSQL
- **THEN** the backup holds the rows and the files from the same point in time.

### Requirement: backup-verify-hash

When a backup reads a registry release file, the server SHALL stop the backup if the bytes do not match the SHA-256 content key.

#### Scenario: Corrupt source refused at backup
- **WHEN** a release file in the blob store does not match its SHA-256 content key
- **THEN** the backup stops with an error that names the release, the version, and the SHA-256 key.

### Requirement: backup-manifest-shape

When a backup reads a release row with a file hash outside 64 lowercase hex characters, the server SHALL stop the backup with an error that names the release and version.

#### Scenario: Hostile key rejected
- **WHEN** a release row holds a file hash with path separators or characters outside lowercase hex
- **THEN** the backup stops with an error that names the release and version.

### Requirement: backup-report-size

When a namespace backup copies registry release files, the server SHALL report the count of files and the total bytes in the backup result.

#### Scenario: Size reported
- **WHEN** a namespace backup copies registry release files
- **THEN** the backup result reports the count of registry files and the total bytes copied.

### Requirement: backup-authorized-audited

When a principal creates an installation backup that holds registry files, the server SHALL check the server:backup action and write an audit entry for the backup.

#### Scenario: Backup checked and recorded
- **WHEN** a principal creates an installation backup that holds registry files
- **THEN** the server allows the call only with the server:backup action on the installation and writes an audit entry for the backup.

### Requirement: check-registry-files-on-restore

When a restore reads a namespace backup that names a registry file, the server SHALL refuse the restore if that file is missing.

#### Scenario: Missing file fails restore
- **WHEN** a backup names a registry file that the backup does not hold
- **THEN** the restore stops with an error that names the missing SHA-256 key and makes no registry file visible.

### Requirement: restore-manifest-shape

When a restore reads a backup manifest with a registry file key outside 64 lowercase hex characters, the server SHALL refuse the restore before any registry file write.

#### Scenario: Hostile manifest rejected
- **WHEN** a backup manifest holds a registry file key outside 64 lowercase hex characters
- **THEN** the restore stops with an error that names the bad key and makes no registry file visible.

### Requirement: restore-check-before-write

When a restore reads a namespace backup with registry files, the server SHALL check all named files before making any registry file visible.

#### Scenario: Partial manifest writes nothing
- **WHEN** a backup manifest is incomplete or corrupt
- **THEN** the target store makes no new registry file visible from the backup.

### Requirement: restore-verify-hash

When a restore writes a registry file, the server SHALL refuse the file if its bytes do not match its SHA-256 content key.

#### Scenario: Corrupt bytes refused
- **WHEN** a backup file does not match its SHA-256 content key
- **THEN** the restore stops with an error that names the SHA-256 key and makes no registry file visible.

#### Scenario: Valid files land under target ID
- **WHEN** a backup with registry files is restored to another installation
- **THEN** the target blob store holds each release file under namespaces/<namespace ID>/registry/sha256/ keyed by the target namespace ID.

#### Scenario: Pre-existing key hash-checked
- **WHEN** the target store already holds different bytes under a SHA-256 key of the backup
- **THEN** the restore stops with an error that names the SHA-256 key and makes no registry file visible.

### Requirement: restore-idempotent-retry

When a registry file restore stops midway, the server SHALL remove only partial files this restore staged so a retry with the same backup completes.

#### Scenario: Midway failure leaves no partial files
- **WHEN** a restore stops after staging part of the registry files
- **THEN** the target store holds no partial registry file and a retry with the same backup completes the copy.

#### Scenario: Retry over existing keys completes
- **WHEN** a restore runs twice onto a target that already holds part of the SHA-256 keys
- **THEN** the restore keeps the matching keys and writes the missing keys.

### Requirement: restore-authorized-audited

When a principal restores an installation backup that holds registry files, the server SHALL check the server:restore action and write an audit entry for the restore.

#### Scenario: Restore checked and recorded
- **WHEN** a principal restores an installation backup that holds registry files
- **THEN** the server allows the call only with the server:restore action on the installation and writes an audit entry for the restore.and the count of registry files.

### Requirement: Attempt-scoped target writes

The server SHALL write each backup attempt only under `backups/<backup id>/<attempt>/`.

#### Scenario: Stale delete after survivor finish
- **WHEN** a stale holder issues a late delete after the survivor committed finish
- **THEN** the survivor files remain readable and Check reports complete

### Requirement: Manifest names the attempt

When a backup attempt writes its manifest, the server SHALL record the claim fencing token as the attempt in the backups row and in the manifest.

#### Scenario: Attempt mismatch refuses finish
- **WHEN** the manifest attempt differs from the claim fencing token
- **THEN** the finish step fails without marking the backup succeeded

### Requirement: Fenced manifest write

When a backup attempt writes state, the server SHALL refuse the write unless the caller still holds the claim fencing token.

#### Scenario: Stale manifest refused
- **WHEN** a stale holder tries to write the manifest with an old fencing token
- **THEN** the manifest write fails and the live attempt is unchanged

### Requirement: Finish verification

When the finish step runs, the server SHALL check sizes and blob copies of the attempt prefix with Check before the fenced finish write.

#### Scenario: Truncated file fails finish
- **WHEN** a listed file of the attempt prefix is missing or its size differs from the manifest
- **THEN** the finish step fails with `backup.corrupt` and the backup does not read succeeded

### Requirement: Fenced finish commit

When the finish step commits, the server SHALL check the live claim and compare the manifest attempt with the attempt that the backups row records, in the same transaction. The finish step SHALL take the attempt from the backups row, not from the fencing token of its own claim.

#### Scenario: Stale finish refused
- **WHEN** the claim fencing token moved before the finish commit
- **THEN** the commit is refused and the backup stays running

#### Scenario: Takeover after the write step
- **WHEN** the write step was recorded under one claim and a later claim runs the finish step
- **THEN** the finish step checks and commits the prefix of the attempt that the backups row records

### Requirement: Takeover uses a new prefix

When a backup is reclaimed after lease expiry, the server SHALL run the next attempt under a new attempt prefix.

#### Scenario: Takeover writes new prefix
- **WHEN** another worker reclaims the backup after lease expiry
- **THEN** the new attempt writes only under its own prefix and the old prefix stays until cleanup

### Requirement: Orphan prefix cleanup

When a backup finishes, the server SHALL delete each non-live attempt prefix of that backup under the live claim.

#### Scenario: Orphan prefix deleted
- **WHEN** a backup finished on a new attempt while an older attempt prefix remains
- **THEN** the non-live prefix is deleted and the finished backup stays complete

#### Scenario: Recreated stale prefix removed again
- **WHEN** a stale writer recreates its prefix after cleanup deleted it
- **THEN** the next list removes it and the live prefix stays complete

### Requirement: Live pointer names the attempt

When the finish step runs, the server SHALL write the fixed object `backups/<backup id>/live.json`, which holds only the attempt of the backups row in one fixed byte form, from the live-claim holder, after Check passed on the prefix of that attempt, after a new check of the claim, and before the fenced finish commit.

#### Scenario: Pointer written before the finish commit
- **WHEN** Check passed on the prefix of the row attempt and the claim is live
- **THEN** the holder writes the pointer with the row attempt, and then commits finish

#### Scenario: Stale holder writes no pointer
- **WHEN** the claim moved before the pointer put
- **THEN** the holder writes no pointer and the pointer of the survivor is unchanged

### Requirement: Pointer writes give one result on every store

When the server writes the pointer, it SHALL read the pointer before the put and put it only when it is absent, SHALL read it again after `ErrExists` instead of treating `ErrExists` as the result, SHALL NOT replace a pointer that names another attempt, and SHALL give the same result on a store that refuses a second put and on a store that replaces the object.

#### Scenario: Second run of the finish step
- **WHEN** the finish step runs a second time for one backup id and the pointer already names the row attempt
- **THEN** the holder writes no pointer and goes on to the commit, on a store with conditional writes and on a store without them

#### Scenario: Two puts on a store with conditional writes
- **WHEN** two holders read no pointer, both put it, and the store refuses the second put with `ErrExists`
- **THEN** the holder that got `ErrExists` reads the pointer, finds the row attempt, and goes on to the commit

#### Scenario: Two puts on a store without conditional writes
- **WHEN** two holders read no pointer, both put it, and the store replaces the object
- **THEN** the pointer holds the row attempt in the same bytes, and each holder goes on to the commit

#### Scenario: Pointer names another attempt
- **WHEN** the pointer already names an attempt that differs from the backups row
- **THEN** the holder does not replace it on any store, the finish step fails with `backup.corrupt`, the backup does not read succeeded, and cleanup deletes nothing

### Requirement: Reader fails closed on the pointer

When a reader reads a backup, the server SHALL read the pointer with a size limit, build the attempt prefix with the attempt allowlist, require that the manifest in that prefix names the same attempt and backup id, and run Check on that prefix. A reader that has the backups row SHALL also require that the pointer attempt equals the row attempt. On any failure the server SHALL report `backup.corrupt` and SHALL NOT list the parent prefix.

#### Scenario: Missing pointer
- **WHEN** the target holds the attempt prefix and the manifest but no pointer
- **THEN** Check reports `backup.corrupt` and the reader does not list the parent prefix

#### Scenario: Pointer and manifest differ
- **WHEN** the pointer names an attempt whose manifest names another attempt or backup id
- **THEN** Check reports `backup.corrupt`

#### Scenario: Pointer and row differ
- **WHEN** the check route reads a pointer that names another attempt than the backups row
- **THEN** Check reports `backup.corrupt`

### Requirement: Cleanup keeps the pointed prefix

When cleanup runs, the server SHALL run it only after the pointer reads the attempt of the backups row, SHALL keep the prefix of that attempt, and SHALL NOT delete the prefix that the pointer names or the pointer itself.

#### Scenario: Cleanup before the pointer
- **WHEN** the pointer is not yet written
- **THEN** cleanup deletes nothing

### Requirement: Restore reads the live prefix

When a restore reads a backup, the server SHALL read only the attempt prefix named by the pointer and confirmed by the finished manifest, and SHALL run Check on that prefix before it changes anything.

#### Scenario: Restore with two prefixes
- **WHEN** a backup target holds two attempt prefixes
- **THEN** the restore reads only the attempt named by the pointer, after `Check` passes on that prefix

#### Scenario: Old unscoped layout refused
- **WHEN** the target holds only the old unscoped layout with no attempt prefix
- **THEN** the restore fails without reading files outside an attempt prefix

### Requirement: Registry file manifest object

A backup SHALL include a `registryFiles` object and write one entry per unique file with its SHA-256 key, size, release, version, and a section version field.

#### Scenario: Entry shape fixed
- **WHEN** a namespace backup holds registry files
- **THEN** each entry holds the 64 lowercase hex SHA-256 key, the size in bytes, and the release name and version.

#### Scenario: No release files
- **WHEN** the backup has no registry files
- **THEN** the writer emits an empty object and the restore accepts it without a warning.

### Requirement: Require the registry file object

The server SHALL refuse a missing or null `registryFiles` field before staging a restore. The restore step that writes the registry files SHALL refuse such a manifest too, before it writes any file, and SHALL NOT rely on the first check.

#### Scenario: Incomplete manifest
- **WHEN** an operator checks a backup whose manifest omits the field or sets it to null
- **THEN** the check returns ErrCorrupt and stages no data.

#### Scenario: Restore step without the object
- **WHEN** the step that writes the registry files gets a manifest without the object
- **THEN** the step returns ErrCorrupt and writes no file.

### Requirement: Flat read count of the state blob check

A backup SHALL read the state versions, the workspaces and the data keys of the sealed state blobs that it checks with one store read of each kind for each page of at most 500 blobs, so that the number of reads does not grow with the number of state versions.

#### Scenario: Backup on 3 and on 30 state versions
- **WHEN** a backup runs on an installation with 3 workspaces that hold state and on one with 30
- **THEN** both runs make the same number of store reads for the state versions, the workspaces and the keys

#### Scenario: Blob that the page did not load
- **WHEN** the check opens a state blob whose version or workspace does not exist
- **THEN** the open fails with the same error as an open without a page

### Requirement: Second start names the running operation

When a backup start or a restore start finds an operation of its kind that runs, the server SHALL answer 409 with the code `backup.already-running` or `restore.already-running` and the ID of the running operation. The answer SHALL NOT name an operation of the other kind, because each kind has its own action.

#### Scenario: Second backup start
- **WHEN** a backup runs and a second backup start arrives
- **THEN** the answer is 409 with the code `backup.already-running` and the ID of the running backup

#### Scenario: Second restore start
- **WHEN** a restore runs and a second restore start arrives
- **THEN** the answer is 409 with the code `restore.already-running` and the ID of the running restore

### Requirement: Backup command does not advise a rerun

When the server answers `backup.already-running`, the backup command SHALL say that the server continues the named backup and give the read of its state, and SHALL NOT tell the operator to run the backup again.

#### Scenario: Hostile ID in the answer
- **WHEN** the answer names an ID that is not a backup ID
- **THEN** the command prints no such text

### Requirement: Refused restore start is audited

When the server refuses a restore start, in the handler or in the restore service, the server SHALL write one audit entry of the action `server:restore` with the outcome `denied` for a 4xx answer or `failure` for a 5xx answer, and SHALL NOT put pointer text or an object key in it. The entry SHALL name the backup only when the request holds a valid backup ID.

#### Scenario: Unknown backup
- **WHEN** a restore start names a backup that does not exist
- **THEN** one entry with the outcome `denied` names the backup ID

#### Scenario: Body that is not valid
- **WHEN** a restore start has a body that is not valid or a backup ID that is not valid
- **THEN** one entry with the outcome `denied` names no backup and holds no text of the body

### Requirement: One blob list in memory

A backup SHALL hold its blob references in one list: the store collector SHALL keep no set of the added keys, and the copy SHALL record the stored size and MD5 in that list and SHALL NOT build a second list of manifest entries. The backup SHALL name each blob key once in the manifest. It SHALL refuse a snapshot that names one blob key with another size, MD5 or seal flag, before the first copy, with `ErrConflictingBlob`.

#### Scenario: Key named twice with the same bytes
- **WHEN** the snapshot names one blob key twice with the same size, MD5 and seal flag
- **THEN** the backup copies the blob once and the manifest names the key once

#### Scenario: Key named twice with other bytes
- **WHEN** the snapshot names one blob key with two sizes, two MD5s or two seal flags
- **THEN** the backup fails with `ErrConflictingBlob`, copies no blob of that key and writes no manifest

#### Scenario: Damaged blob in a backup before a restore
- **WHEN** the backup before a restore records a live blob as damaged
- **THEN** the manifest leaves out that blob and names each blob that the copy stored

### Requirement: A failed backup names its cause

The server SHALL give each failed backup one cause from the fixed list `state-unreadable`, `blob-missing`, `blob-damaged`, `blob-store`, `data-removed`, `database`, `target`, `refused`, `stopped` and `other`. The error text of the row SHALL name the step that failed and, when it is known, the object. The text SHALL NOT hold driver text, a secret or state content.

#### Scenario: The state of a deleted workspace does not open
- **WHEN** a backup cannot open the state of a deleted workspace
- **THEN** the text names the namespace and the workspace, says that the workspace is deleted, and the cause is `state-unreadable`

#### Scenario: A purge while the backup runs
- **WHEN** a purge removes a workspace after the backup read the data and before it opened the state
- **THEN** the backup fails with the cause `data-removed`, the text names the workspace by its ID and says to start the backup again, and the next backup succeeds

#### Scenario: Damaged bytes of a state
- **WHEN** the bytes of a state are damaged at the start, in the middle or at the end
- **THEN** the text names the namespace and the workspace

#### Scenario: An unknown error
- **WHEN** a backup fails with an error that the server does not know
- **THEN** the cause is `other` and the text names the step and no part of the error

### Requirement: A failed backup writes one log line with its cause

The server SHALL write one log line for each failed backup, with the backup ID, the cause and the text. A name in it SHALL NOT start a new line.

#### Scenario: A name with a line break
- **WHEN** the object of a failed backup has a line break in its name
- **THEN** the log holds one line and the line break is escaped

### Requirement: A failed backup writes one audit entry

The server SHALL write one audit entry with the outcome `failure` and the cause in the transaction that ends the row of a failed backup.

#### Scenario: A backup ends with an error
- **WHEN** a backup fails
- **THEN** the audit log of the installation holds one entry with the backup ID and the cause

#### Scenario: The operation of a backup stopped
- **WHEN** the server marks failed a backup whose operation ended with no end write
- **THEN** the audit log holds one entry with the cause `stopped`

### Requirement: A failed backup does not stop the next one

The server SHALL start a backup after a failed one with no action of a person.

#### Scenario: The cause is gone
- **WHEN** a backup failed and its cause is gone
- **THEN** the next backup starts and succeeds

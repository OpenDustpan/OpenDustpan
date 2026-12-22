# backup Specification Delta

## ADDED Requirements

### Requirement: Lists of a backup in parts

A backup SHALL write its blobs, its damaged blobs and its registry files as three lists in parts of 10,000 entries, where only the last part of a list can have fewer, and the manifest SHALL name each part with its number of entries, its size and its SHA-256 and SHALL NOT name a key of a part.

#### Scenario: More blobs than one manifest held before
- **WHEN** a backup runs on an installation with 450,000 blobs
- **THEN** the backup succeeds, `backup check` accepts it, and the manifest names 45 parts of the blob list

#### Scenario: List with no entry
- **WHEN** a backup has no registry files
- **THEN** the manifest has the list with the count 0 and no part, and the target holds no part object of that list

#### Scenario: Backup before a restore with many missing blobs
- **WHEN** the backup before a restore finds 20,000 live blobs missing
- **THEN** the backup succeeds, and the restore stops with the number of the missing blobs and the first keys

### Requirement: Changed part refused before the swap

The server SHALL compare the size and the SHA-256 of a part with the manifest before it uses an entry of the part, SHALL read at most one byte more than the size in the manifest, and SHALL refuse a list whose keys do not go up from entry to entry and from part to part.

#### Scenario: Missing, cut or changed part
- **WHEN** a part of a backup is missing, has one byte fewer, or has one changed byte
- **THEN** `backup check` reports `backup.corrupt`, and a restore fails before maintenance mode with the live data unchanged

#### Scenario: Two parts in each other's place
- **WHEN** two parts of one list are in each other's place in the target
- **THEN** `backup check` and the restore report `backup.corrupt`

#### Scenario: Key two times in two parts
- **WHEN** two parts name the same blob key and the manifest holds the correct SHA-256 of both
- **THEN** `backup check` and the restore report `backup.corrupt`

#### Scenario: Part changed after the check step
- **WHEN** a part changes in the target between the check step and the copy step of a restore
- **THEN** the copy step stops and writes no live blob from that part

### Requirement: A backup reads what it writes

The backup SHALL decode each part and the manifest with the function of the reader before it stores them, and the writer and the reader SHALL take each limit from one value.

#### Scenario: Largest manifest
- **WHEN** each list of a manifest has the largest number of entries and the longest entries that the limits allow
- **THEN** the backup stores the manifest and the reader accepts it

#### Scenario: Small limit
- **WHEN** a service has a limit of 2 parts and the export names more blobs than 2 parts hold
- **THEN** the writer refuses the export, and the reader with the same limit refuses such a manifest

### Requirement: List above the limit refused before the copy

When a list of a backup has more entries than its limit, the server SHALL fail the backup before it copies the first blob, with the code `backup.list-too-long` and a text that names the list, the number and the limit.

#### Scenario: Too many blobs
- **WHEN** the export names more blobs than the limit
- **THEN** the backup fails with `backup.list-too-long`, and the target holds no blob and no manifest of this backup

#### Scenario: Too many unverified keys in a manifest
- **WHEN** a manifest names more than 10,000 unverified keys
- **THEN** `backup check` and the restore report `backup.corrupt`

### Requirement: Pinned manifest bytes

A restore SHALL pin the SHA-256 of the exact bytes of `manifest.json`, SHALL refuse a manifest with a member that the server does not know, and SHALL refuse a manifest whose bytes changed after the pin.

#### Scenario: White space changed after the pin
- **WHEN** the manifest gets one more space after the stage step
- **THEN** the next step of the restore fails with `backup.corrupt`

#### Scenario: Unknown member
- **WHEN** the manifest has a member that the server does not know
- **THEN** `backup check` and the restore report `backup.corrupt`

### Requirement: Backup answers give numbers

The answers of the read of a backup and of the read of a restore SHALL give the number and the bytes of the blobs and of the registry files and the number of the damaged blobs, and SHALL NOT give the entries of these lists.

#### Scenario: Read of a large backup
- **WHEN** a client reads a backup with 450,000 blobs
- **THEN** the answer has `blobCount` 450000 and no list of blobs

## MODIFIED Requirements

### Requirement: Registry file manifest object

A backup SHALL include a `registryFiles` object with a version field, and write one entry per unique file of a namespace with the namespace ID, its SHA-256 key, size, release and version in the parts of that list.

#### Scenario: Entry shape fixed
- **WHEN** a namespace backup holds registry files
- **THEN** each entry holds the namespace ID, the 64 lowercase hex SHA-256 key, the size in bytes, and the release name and version.

#### Scenario: No release files
- **WHEN** the backup has no registry files
- **THEN** the writer emits the object with the count 0 and no part, and the restore accepts it without a warning.

### Requirement: One blob list in memory

A backup SHALL hold its blob references in one list: the store collector SHALL keep no set of the added keys, and the copy SHALL record the stored size and MD5 in that list and SHALL NOT build a second list of entries. The backup SHALL hold the encoded entries of one part at a time. It SHALL name each blob key once in the parts. It SHALL refuse a snapshot that names one blob key with another size, MD5 or seal flag, before the first copy, with `ErrConflictingBlob`. A check and a restore SHALL read the blob list one part at a time, and SHALL NOT hold the entries of all parts.

#### Scenario: Key named twice with the same bytes
- **WHEN** the snapshot names one blob key twice with the same size, MD5 and seal flag
- **THEN** the backup copies the blob once and the parts name the key once

#### Scenario: Key named twice with other bytes
- **WHEN** the snapshot names one blob key with two sizes, two MD5s or two seal flags
- **THEN** the backup fails with `ErrConflictingBlob`, copies no blob of that key and writes no manifest

#### Scenario: Damaged blob in a backup before a restore
- **WHEN** the backup before a restore records a live blob as damaged
- **THEN** the blob list leaves out that blob and names each blob that the copy stored

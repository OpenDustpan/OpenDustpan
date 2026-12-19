## ADDED Requirements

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

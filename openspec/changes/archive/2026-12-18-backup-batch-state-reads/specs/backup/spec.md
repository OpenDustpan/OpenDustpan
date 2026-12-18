## ADDED Requirements

### Requirement: Flat read count of the state blob check

A backup SHALL read the state versions, the workspaces and the data keys of the sealed state blobs that it checks with one store read of each kind for each page of at most 500 blobs, so that the number of reads does not grow with the number of state versions.

#### Scenario: Backup on 3 and on 30 state versions
- **WHEN** a backup runs on an installation with 3 workspaces that hold state and on one with 30
- **THEN** both runs make the same number of store reads for the state versions, the workspaces and the keys

#### Scenario: Blob that the page did not load
- **WHEN** the check opens a state blob whose version or workspace does not exist
- **THEN** the open fails with the same error as an open without a page

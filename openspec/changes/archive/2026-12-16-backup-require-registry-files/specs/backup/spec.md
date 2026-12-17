## ADDED Requirements

### Requirement: Registry file manifest object

A backup SHALL include a `registryFiles` object and write one entry per unique file with its SHA-256 key, size, release, version, and a section version field.

#### Scenario: Entry shape fixed
- **WHEN** a namespace backup holds registry files
- **THEN** each entry holds the 64 lowercase hex SHA-256 key, the size in bytes, and the release name and version.

#### Scenario: No release files
- **WHEN** the backup has no registry files
- **THEN** the writer emits an empty object and the restore accepts it without a warning.

### Requirement: Require the registry file object

The server SHALL refuse a missing or null `registryFiles` field before staging a restore. The SDK SHALL refuse a nil registry file section before writing any file.

#### Scenario: Incomplete manifest
- **WHEN** an operator checks a backup whose manifest omits the field or sets it to null
- **THEN** the check returns ErrCorrupt and stages no data.

#### Scenario: Direct restore
- **WHEN** an embedder supplies a nil section
- **THEN** the restore returns ErrCorrupt and writes no files.

## REMOVED Requirements

### Requirement: restore-warn-channel
**Reason**: No release shipped a backup writer that omits the object.
**Migration**: Run `opendustpan backup` again on the source if the manifest lacks the object.

### Requirement: registry-file-entry-shape
**Reason**: The old reader scenario describes an unshipped version. Registry file manifest object retains the entry fields.
**Migration**: The current backup writer already emits this object.

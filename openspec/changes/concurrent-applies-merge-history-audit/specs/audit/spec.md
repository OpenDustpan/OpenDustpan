## ADDED Requirements

### Requirement: Merged audit trace

When the server commits a merge, the server SHALL write one immutable audit entry per merged version with its claim, parent, base and job IDs.

#### Scenario: Merged audit entry
- **WHEN** a merge commits
- **THEN** the audit log holds one entry for that version with its claim, parent, base and job IDs

#### Scenario: Three claim audit
- **WHEN** three disjoint claims merge
- **THEN** three entries each name one claim and the same base

#### Scenario: Filter by claim
- **WHEN** a caller filters audit by claim ID
- **THEN** the audit read filtered by one claim ID returns the merged entry

### Requirement: Audit has no secrets

When the server writes the merged audit entry, the server SHALL exclude plain secret values.

#### Scenario: No plain secret in audit
- **WHEN** a merge combines sealed values
- **THEN** the merged entry holds only masked values and identifiers

### Requirement: Audit authorization

While serving the merged audit entry, the server SHALL check audit read action on the namespace.

#### Scenario: Denied audit read
- **WHEN** a caller without audit read action requests the merged entry
- **THEN** the server denies the read with 403

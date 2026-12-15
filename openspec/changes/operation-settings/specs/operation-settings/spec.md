## ADDED Requirements

### Requirement: Standard project

The system SHALL use the supported tool defaults and report their origins, and SHALL refuse a default that the platform limits do not allow.

#### Scenario: Standard project

- **WHEN** no overrides are selected
- **THEN** the system must use the supported tool defaults and report their origins

#### Scenario: Standard project refused

- **WHEN** no overrides are selected and the platform limits of the pool do not allow the standard image
- **THEN** the system must refuse the start, name the image and the pool, and write an audit entry with the outcome denied

### Requirement: Separate sources

The system SHALL resolve the protected file and pinned rules independently without opening credentials.

#### Scenario: Separate sources

- **WHEN** the unit selects repository commands and profile rules
- **THEN** the system must resolve the protected file and pinned rules independently without opening credentials

#### Scenario: Separate sources refused

- **WHEN** the resolution of a settings source would open a credential or run a login
- **THEN** the system must refuse the resolution before the credential opens and write an audit entry with the outcome denied

### Requirement: Explicit source missing

The system SHALL refuse execution and name the missing source without fallback.

#### Scenario: Explicit source missing

- **WHEN** the selected profile or protected file cannot be read
- **THEN** the system must refuse execution, name the missing source without fallback and write an audit entry with the outcome denied

### Requirement: Fields of a proposed revision

The system SHALL accept from a proposed revision only the image, the commands of the operation kind and the timeouts.

#### Scenario: Proposed field outside the allowlist

- **WHEN** a proposed file sets the pool, the identity, the network access or a credential reference
- **THEN** the system must refuse the file, write an audit entry with the outcome denied and not use the trusted value as a silent replacement

### Requirement: Untrusted proposed file

The system SHALL check a proposed file at the boundary before use.

#### Scenario: Malformed, oversized or unknown-field file

- **WHEN** a proposed file is above the size limit, is not valid, has a duplicate key or has an unknown field
- **THEN** the system must refuse the file before use and write an audit entry with the outcome denied

#### Scenario: Path outside the repository

- **WHEN** the path of a proposed file has `..`, is absolute, or names a symbolic link or a submodule
- **THEN** the system must refuse the file before the read and write an audit entry with the outcome denied

#### Scenario: Unreadable profile reference

- **WHEN** a proposed file names a profile that the caller cannot read
- **THEN** the system must refuse the file without a read of that profile and write an audit entry with the outcome denied

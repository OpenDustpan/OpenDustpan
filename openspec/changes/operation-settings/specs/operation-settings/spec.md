## ADDED Requirements

### Requirement: Standard project

The system SHALL use the supported tool defaults and report their origins.

#### Scenario: Standard project

- **WHEN** no overrides are selected
- **THEN** the system must use the supported tool defaults and report their origins

### Requirement: Separate sources

The system SHALL resolve the protected file and pinned rules independently without opening credentials.

#### Scenario: Separate sources

- **WHEN** the unit selects repository commands and profile rules
- **THEN** the system must resolve the protected file and pinned rules independently without opening credentials

### Requirement: Explicit source missing

The system SHALL refuse execution and name the missing source without fallback.

#### Scenario: Explicit source missing

- **WHEN** the selected profile or protected file cannot be read
- **THEN** the system must refuse execution and name the missing source without fallback

## ADDED Requirements

### Requirement: The config service checks the groups of an access limit

The service that saves an access limit SHALL refuse a text that names a group when the caller may not manage groups, for every save path. Without a group check, it SHALL refuse every save of an access limit. A failed decision SHALL answer 503 with the code `gate.unavailable` and an audit entry with the outcome failure.

#### Scenario: A save path that skips the handler
- **WHEN** a caller who may not manage groups saves a limit that names a group through the service directly
- **THEN** the service returns `ErrLimitGroupReach` and stores nothing

#### Scenario: The decision fails
- **WHEN** the access decision fails during the save of a limit that names a group
- **THEN** the server answers 503 with the code `gate.unavailable`, stores nothing, and writes one audit entry with the outcome failure and no denied entry

#### Scenario: No group check is configured
- **WHEN** the service has no group check
- **THEN** each save of an access limit fails with `ErrUnavailable`

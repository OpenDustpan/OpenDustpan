## ADDED Requirements

### Requirement: Show the effective value of a size limit

The declared default of a size limit SHALL be the value that the server applies when no layer sets the limit. The value 0 SHALL stay valid and SHALL mean the same as that default.

#### Scenario: Read an unset size limit
- **WHEN** a principal reads the installation settings and no layer sets `max-body-bytes-in-flight`
- **THEN** the key answers 134217728 with the source default

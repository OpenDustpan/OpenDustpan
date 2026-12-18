## ADDED Requirements

### Requirement: ceiling-grants-need-read-access

The agent list SHALL answer a ceiling grant of an agent only to a caller that holds `server:read-access` on the installation for a grant on the installation, or `namespace:read-access` on the namespace for a grant on a namespace. An error of the authorizer SHALL answer the error and no row.

#### Scenario: caller without read-access
- **WHEN** a caller with `server:read-principals` and without `server:read-access` lists the principals of the kind `agent`
- **THEN** the record of Dusty has its sponsors and its creator, and no ceiling grant on the installation

#### Scenario: authorizer that fails
- **WHEN** the authorizer cannot decide the read of a ceiling grant
- **THEN** the list answers the error and no row

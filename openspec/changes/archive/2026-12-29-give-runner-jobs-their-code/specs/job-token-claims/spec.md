## ADDED Requirements

### Requirement: A location with no connection is never protected

The server SHALL set the flag false for a job whose code location has no Git host connection, also when the ref equals a protected branch name, and SHALL NOT ask the source filter for it.

#### Scenario: Protected name with no connection keeps the flag false
- **WHEN** a job starts from a ref that equals a protected branch name and the location has no connection
- **THEN** the job record holds the flag false
- **THEN** the source filter is not asked

## MODIFIED Requirements

### Requirement: Job record fixes the protected flag

When the server starts a job, the server SHALL set in the job record whether the ref of the code location is a protected branch of the namespace, and SHALL NOT change the flag afterwards.

#### Scenario: Protected ref sets the flag
- **WHEN** a job starts through a Git host connection from a ref that equals a protected branch name of its namespace
- **THEN** the job record holds the flag true

#### Scenario: Other ref keeps the flag false
- **WHEN** a job starts from a ref that equals no protected branch name
- **THEN** the job record holds the flag false

#### Scenario: Later filter change does not change the flag
- **WHEN** the protected branches of the namespace change after the job started
- **THEN** the job record keeps the flag that it got at start

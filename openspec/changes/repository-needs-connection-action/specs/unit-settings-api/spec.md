## ADDED Requirements

### Requirement: A change of the repository needs the permission on the connection

The server SHALL ask for `namespace:use-git-host-connection` on the namespace when a write of the settings of a unit sets another repository, or when it changes or clears the connection. The rule SHALL apply also when the settings name no connection and when the namespace has no default connection. A refusal SHALL change nothing and SHALL write a denied audit entry. The limit for repeated refusals of one caller applies to the entries. The answer SHALL name the missing action and the action that a person needs to grant it. A write that keeps the repository and the connection SHALL NOT need the action, except with an `Idempotency-Key`.

#### Scenario: Another repository of the default connection
- **WHEN** a person with only `unit:manage` sets another repository and names no connection
- **THEN** the server answers 403, the settings stay, and the audit log holds one denied entry with the action

#### Scenario: Another repository of a named connection
- **WHEN** the settings name a connection, and the same person changes only the repository
- **THEN** the write needs the action

#### Scenario: A namespace with no connection
- **WHEN** the namespace has no Git host connection, and the same person sets a repository
- **THEN** the server answers 403

#### Scenario: A cleared connection
- **WHEN** the settings name a connection, and the same person clears it and keeps the repository
- **THEN** the server answers 403, also when the default connection cannot be read

#### Scenario: Other settings
- **WHEN** the same person changes the runner pool and keeps the repository
- **THEN** the server stores the change

#### Scenario: A write with a key
- **WHEN** the same person sends the repository with an `Idempotency-Key`, alone or in a bulk call
- **THEN** the server refuses the write of that unit

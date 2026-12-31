## ADDED Requirements

### Requirement: A change of the repository, the connection or the branch needs the permission on the connection

The server SHALL ask for `namespace:use-git-host-connection` on the namespace when a write of the settings of a unit changes `codeLocation.connection`, `codeLocation.repository` or `codeLocation.ref`: it sets, changes or clears one of them. A `DELETE` of the settings of a unit that names one of these three fields SHALL need the action too, because it clears those fields. The rule SHALL apply also when the settings name no connection and when the namespace has no default connection. A refusal SHALL change nothing, SHALL write a denied audit entry, and SHALL answer 403 with the code `access.denied` that names the missing action, the field or fields that triggered the refusal, and the action that a person needs to grant it. The answer SHALL NOT reveal unavailable connection names or name a connection from the request. The limit for repeated refusals of one caller applies to the entries. A write that keeps these three fields SHALL NOT need the action, except with an `Idempotency-Key` when its body names one of them. A `DELETE` of a record that names none of them SHALL NOT need the action.

#### Scenario: Another repository of the default connection
- **WHEN** a person with only `unit:manage` sets another repository and names no connection
- **THEN** the server answers 403, the settings stay, and the audit log holds one denied entry with the action

#### Scenario: Another repository of a named connection
- **WHEN** the settings name a connection, and the same person changes only the repository
- **THEN** the write needs the action

#### Scenario: A namespace with no connection
- **WHEN** the namespace has no Git host connection, and the same person sets a repository, a connection or a branch
- **THEN** the server answers 403

#### Scenario: A cleared connection
- **WHEN** the settings name a connection, and the same person clears it and keeps the repository
- **THEN** the server answers 403, also when the default connection cannot be read

#### Scenario: A change of only the branch
- **WHEN** the settings name a repository and a branch, and the same person changes or clears only the branch
- **THEN** the server answers 403

#### Scenario: Other settings
- **WHEN** the same person changes the runner pool or the directory and keeps the connection, the repository and the branch
- **THEN** the server stores the change

#### Scenario: The refusal names the field or fields and no connection value
- **WHEN** a write without the action names an unavailable connection
- **THEN** the answer 403 names the action, the field or fields that triggered it and the action that grants it, and holds no connection ID

#### Scenario: A write with a key
- **WHEN** the same person sends a connection, a repository or a branch with an `Idempotency-Key`, alone or in a bulk call
- **THEN** the server refuses the write of that unit

#### Scenario: A reset of a custom code location
- **WHEN** the settings name a connection, a repository or a branch, and the same person deletes the settings
- **THEN** the server answers 403, the settings stay, and the audit log holds one denied entry with the action

#### Scenario: A reset without a custom code location
- **WHEN** the settings name no connection, repository or branch, for example only the runner pool or the directory, and the same person deletes the settings
- **THEN** the server deletes the settings

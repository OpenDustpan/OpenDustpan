## ADDED Requirements

### Requirement: Only the owner deletes live blobs

The server SHALL delete a live blob only while its database owns the blob store. When it cannot read the row or the markers, it SHALL delete nothing.

#### Scenario: A server on an old copy
- **WHEN** a server starts on a copy of a database whose original changed the token after the copy
- **THEN** it deletes no blob of the original, neither one that it does not know nor one that both databases name

#### Scenario: A server on a fresh copy
- **WHEN** a server starts on a copy whose token is still the current one, and the original runs
- **THEN** it deletes no blob, and both servers stop their deletes

#### Scenario: The store does not answer
- **WHEN** the listing of the markers fails
- **THEN** the delete is refused and the state does not change

### Requirement: Work continues without deletes

A server that does not own the blob store SHALL still serve each read and each write. It SHALL NOT report a refused delete as done.

#### Scenario: A purge while the deletes are stopped
- **WHEN** a person purges a stack while the deletes are stopped
- **THEN** the stack is gone from the lists, the blob purge record stays pending with its reason, and a later run deletes the blobs

#### Scenario: An update while the deletes are stopped
- **WHEN** a person runs `pulumi up` while the deletes are stopped
- **THEN** the update succeeds

### Requirement: An administrator takes the store over

The server SHALL let a principal with the action `installation:take-blob-store` take the blob store over. It SHALL write an audit entry with the person, the time and the reason before it changes a marker.

#### Scenario: The markers changed
- **WHEN** a new unknown marker appeared after the person read the state
- **THEN** the server answers 409 before it changes the token or a marker

#### Scenario: A new database on the old store
- **WHEN** an administrator takes the store over from a new database
- **THEN** the server owns the store and deletes nothing before the wait ends

### Requirement: A pause needs no person

An installation whose servers were all stopped SHALL delete again after the wait, with no action of an administrator, when no other database used the store.

#### Scenario: A long pause
- **WHEN** all servers are stopped for longer than the token period and start again
- **THEN** deletes start after the wait

### Requirement: The state is visible

The server SHALL show the state, its reason, its time and the fixed values in the API. It SHALL count each refused delete in a metric.

#### Scenario: Deletes stopped
- **WHEN** another database uses the store
- **THEN** the API gives the reason `unknown-marker`, the log names the command that shows the state, and the audit log has one entry for the stop

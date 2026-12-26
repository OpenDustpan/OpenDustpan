# state-finalize-retry Specification

## Purpose
A state upload that meets an unavailable store is safe to send again, and only the client sends it again.

## Requirements

### Requirement: Only the client retries a state upload

When the database is unavailable during the finalize of a state upload, the server SHALL answer with the error after one finalize, and SHALL NOT send the finalize transaction again on its own. The retries of the client library of the blob store are not part of this requirement.

#### Scenario: Error returns after one attempt
- **WHEN** the database is unavailable before the finalize of an upload
- **THEN** the server returns the error, no state version becomes current, and the upload stays pending

#### Scenario: Unknown result keeps the content
- **WHEN** the connection to the database fails so that the server cannot know if the finalize committed
- **THEN** the server returns the error and keeps the blob of the upload

#### Scenario: Client sends the upload again
- **WHEN** the client sends the same content again with the same upload capability
- **THEN** the version becomes current

#### Scenario: Repeat after the finalize
- **WHEN** the client sends the same upload again after the finalize
- **THEN** the server answers with the same version and does not finalize again

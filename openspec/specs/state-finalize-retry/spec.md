# state-finalize-retry Specification

## Purpose
A state upload that meets an unavailable store is safe to send again, and only the client sends it again.

## Requirements

### Requirement: Only the client retries a state upload

When a state upload meets a store that is unavailable, the server SHALL answer with the error after one attempt, and SHALL NOT retry on its own.

#### Scenario: Error returns after one attempt
- **WHEN** the store is unavailable before the finalize of an upload
- **THEN** the server returns the error, no state version becomes current, and the upload stays pending

#### Scenario: Client sends the upload again
- **WHEN** the client sends the same content again with the same upload capability
- **THEN** the version becomes current

#### Scenario: Repeat after the finalize
- **WHEN** the client sends the same upload again after the finalize
- **THEN** the server answers with the same version and does not finalize again

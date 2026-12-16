# state-version-client-encrypted Specification

## Purpose
A client can read the `client-encrypted` attribute of a state version to learn whether the client encrypted the state before upload. The attribute describes that version only. It says nothing about encryption on the server.

## Requirements

### Requirement: Show the bit

When a client reads a state version of a workspace, the server SHALL return the client-encrypted bit of that version.

#### Scenario: Encrypted state
- **WHEN** the real OpenTofu CLI applies with state encryption on and the client reads the state version
- **THEN** the field is true

#### Scenario: Plain state
- **WHEN** the real OpenTofu CLI applies with no state encryption and the client reads the state version
- **THEN** the field is false

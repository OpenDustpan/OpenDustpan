## ADDED Requirements

### Requirement: Signing keys follow the namespace ID

The server SHALL keep the trusted signing keys of a namespace under the stable ID of the namespace, so that the keys follow the namespace and not its name.

#### Scenario: Rename keeps the keys
- **WHEN** a namespace is renamed.
- **THEN** the keys are listed under the new name and under no other name.

#### Scenario: Namespace made again
- **WHEN** a namespace is removed and made again under the same name.
- **THEN** the new namespace has no key of the old one.

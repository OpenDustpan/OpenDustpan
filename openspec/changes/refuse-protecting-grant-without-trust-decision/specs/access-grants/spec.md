## ADDED Requirements

### Requirement: Protecting grant needs a trust decision

The server SHALL enforce this rule in the write transaction and SHALL refuse and audit a violation.

#### Scenario: No decision
- **WHEN** a protecting grant lacks a trust decision and the group has identity provider members
- **THEN** the server answers 400 and stores no grant

#### Scenario: Decision given
- **WHEN** the same request sets the trust decision
- **THEN** the server stores the grant

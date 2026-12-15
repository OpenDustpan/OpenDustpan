## ADDED Requirements

### Requirement: One invocation

The system SHALL run Terragrunt once and record separate workspace histories without a discovery job or automatic change order.

#### Scenario: One invocation

- **WHEN** the team runs three units with one authorised context
- **THEN** the system must run Terragrunt once and record separate workspace histories without a discovery job or automatic change order

### Requirement: Limited workspace scope

The system SHALL refuse that request without extending the grant.

#### Scenario: Limited workspace scope

- **WHEN** a request targets a workspace outside the allowed set
- **THEN** the system must refuse that request without extending the grant

### Requirement: Partial failure

The system SHALL report the tool failure, retain committed state and prevent automatic replay.

#### Scenario: Partial failure

- **WHEN** a unit fails after another commits state
- **THEN** the system must report the tool failure, retain committed state and prevent automatic replay

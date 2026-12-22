## ADDED Requirements

### Requirement: One invocation

The system SHALL run Terragrunt once for the workspace of the unit and record its history without a discovery job or automatic change order.

#### Scenario: One invocation

- **WHEN** the team runs Terragrunt on a runner for one unit with one authorized context
- **THEN** the system must run Terragrunt once and record the history of the workspace without a discovery job or automatic change order

#### Scenario: Multi-workspace operation refused

- **WHEN** a runner operation of Terragrunt names more than one workspace
- **THEN** the system must refuse the start and write an audit entry with the outcome denied

### Requirement: Limited workspace scope

The system SHALL refuse that request without extending the grant.

#### Scenario: Limited workspace scope

- **WHEN** a request targets a workspace outside the allowed set
- **THEN** the system must refuse that request without extending the grant and write an audit entry with the outcome denied

#### Scenario: Branch retargets a unit

- **WHEN** a branch changes the `cloud` block of a unit to another workspace of the namespace that the starter can write
- **THEN** the system must refuse each request for that workspace, write an audit entry with the outcome denied and not extend the set

### Requirement: Gates of each workspace

The system SHALL refuse a state write or a lock for a workspace whose own gates did not pass.

#### Scenario: Gates did not pass

- **WHEN** a Terragrunt invocation sends a state write or a lock for a workspace whose own approval, freeze or approval default did not pass
- **THEN** the backend must refuse the request and write an audit entry with the outcome denied

### Requirement: Partial failure

The system SHALL report the tool failure, retain committed state and prevent automatic replay.

#### Scenario: Partial failure

- **WHEN** a unit fails after another commits state
- **THEN** the system must report the tool failure, retain committed state, prevent automatic replay and write an audit entry with the outcome denied for a refused replay

#### Scenario: Unit that depends on the failed unit

- **WHEN** a unit fails and another unit depends on it, directly or through other units
- **THEN** the dependent unit must not apply, and the report must name the failed unit

#### Scenario: Unit without that dependency

- **WHEN** a unit fails and another unit does not depend on it
- **THEN** the other unit must still apply

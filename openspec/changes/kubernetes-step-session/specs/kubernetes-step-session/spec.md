## ADDED Requirements

### Requirement: Limit launcher authority to one step

The Kubernetes coordinator and server SHALL enforce the following rules for
the proposed execution mode under the active phase claim.

#### Scenario: Two pods start

- **WHEN** two pod UIDs request authority for the same step
- **THEN** only one binding commits
- **AND** the server audits the rejected request

#### Scenario: Request outside the grant

- **WHEN** a step asks for another step’s credentials or phase completion
- **THEN** the server denies and audits the request
- **AND** the phase does not advance

#### Scenario: Claim lost

- **WHEN** the claim expires during a step
- **THEN** the server rejects subsequent log, credential and result calls
- **AND** the coordinator cannot obtain a tool credential

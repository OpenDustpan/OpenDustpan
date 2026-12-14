## ADDED Requirements

### Requirement: Schedule one Kubernetes Job per step

The Kubernetes coordinator and server SHALL enforce the following rules for
the proposed execution mode under the active phase claim.

#### Scenario: Two ordered steps

- **WHEN** a claim has two steps and the first pod is running
- **THEN** only the first Job exists
- **AND** the second Job starts only after the first result and termination are confirmed

#### Scenario: Lost create response

- **WHEN** the API loses the create response and a different Job has the same name
- **THEN** the coordinator refuses adoption and records the UID mismatch
- **AND** the replacement gets no handoff

#### Scenario: Changed pod template

- **WHEN** admission adds a capability or changes the service account
- **THEN** the coordinator refuses the pod and records the field
- **AND** the launcher gets no session

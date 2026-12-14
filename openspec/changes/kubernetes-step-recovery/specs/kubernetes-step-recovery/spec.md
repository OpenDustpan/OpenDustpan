## ADDED Requirements

### Requirement: Reconcile step results and termination

The Kubernetes coordinator and server SHALL enforce the following rules for
the proposed execution mode under the active phase claim.

#### Scenario: Missing result

- **WHEN** Kubernetes reports Complete without a matching step end
- **THEN** the server refuses success and records the reason
- **AND** the next step receives no grant

#### Scenario: Cancel during node loss

- **WHEN** the pod disappears from the API without termination evidence
- **THEN** the server records the uncertainty and blocks advancement
- **AND** the coordinator retains the volume for reconciliation

#### Scenario: Takeover after apply starts

- **WHEN** a prior claim recorded a changing step start
- **THEN** the phase fails even if the earlier step ended
- **AND** no second apply starts

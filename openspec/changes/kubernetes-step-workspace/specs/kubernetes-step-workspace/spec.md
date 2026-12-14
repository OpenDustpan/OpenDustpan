## ADDED Requirements

### Requirement: Keep a checkout across step pods

The Kubernetes coordinator and server SHALL enforce the following rules for
the proposed execution mode under the active phase claim.

#### Scenario: Checkout continuity

- **WHEN** the next pod opens the checkout as the same non-root user
- **THEN** it can read the prior tool output
- **AND** its home and credential directory are fresh

#### Scenario: Fresh checkout on takeover

- **WHEN** a new claim can restart the phase
- **THEN** the coordinator assigns a new PVC UID
- **AND** the former checkout is absent

#### Scenario: Volume deletion fails

- **WHEN** the storage provider refuses deletion
- **THEN** the operator sees the retained UID and reason
- **AND** cleanup retries by UID without deleting a replacement

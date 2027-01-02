## MODIFIED Requirements

### Requirement: Idle timeout of a change order

The system SHALL show the effective idle timeout in `idleTimeoutSeconds` and the end of the current idle timeout in `expiresAt` of each answer. A terminal change order SHALL have an empty `expiresAt`. The durable schedule `changeorder.reconcile` SHALL implement the expiry requirement of the capability `change-order-expiry`; `expiresAt` SHALL NOT promise expiry for an `applying` order, an order with a newer write, or a namespace whose grant refuses the expiry.

#### Scenario: Effective timeout in each answer
- **WHEN** a person gets a change order in `planning`
- **THEN** the answer has `idleTimeoutSeconds` 2592000 and `expiresAt` 30 days after `updatedAt`, and a change order in a terminal state has an empty `expiresAt`

#### Scenario: Expired answer
- **WHEN** the hourly reconcile expires an idle change order
- **THEN** a later get answers state `expired`, the incremented version, and an empty `expiresAt`

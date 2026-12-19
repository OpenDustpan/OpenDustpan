# change-order-api Specification

## Purpose
The REST API of change orders: create, list, read and close a change order of a namespace, and the hourly expiry of an idle change order. This capability covers the actions on each unit, the answers that never tell that an unreadable unit or change order exists, the denial and audit entries, and the error codes. It stops before plans, reviews and the apply, which are in other capabilities.

## Requirements

### Requirement: Create a change order over the API

The system SHALL create a change order in the state `planning` with revision 1 on `POST /api/dustpan/v1/namespaces/{namespace}/change-orders`, SHALL answer a unit that the caller cannot read with `changeorder:read` as an unknown unit, SHALL then require `changeorder:author` on each unit of the request, SHALL write one denial entry for each refusal, SHALL accept `Idempotency-Key`, and SHALL write one audit entry in the transaction of the create.

#### Scenario: Create with two units

- **WHEN** a person with `changeorder:author` on a stack and a workspace of `acme` sends a create with a title and both unit IDs
- **THEN** the server answers `201` with the change order in `planning` and revision 1, and the audit log has one entry with the action `changeorder:author`, the object `acme` and one `unit.NNN` change for each unit

#### Scenario: Missing action on one unit

- **WHEN** a person who can read the stack and the workspace with `changeorder:read`, with `changeorder:author` on the stack only, sends a create with both units
- **THEN** the server answers `403` with `access.denied` and the action `changeorder:author`, stores nothing, and writes one denial entry

#### Scenario: Unit that the person cannot read

- **WHEN** a person with `changeorder:author` on the stack sends a create with the stack and a workspace that the person cannot read with `changeorder:read`
- **THEN** the server answers `400` with `changeorder.invalid` and the same message and index as for an unknown unit ID, stores nothing, and writes one denial entry

#### Scenario: Unit that the person cannot read and cannot author

- **WHEN** a person with no action on a workspace sends a create with that workspace
- **THEN** the server answers `400` with `changeorder.invalid` and the same message and index as for an unknown unit ID, never `403`, stores nothing, and writes one denial entry

#### Scenario: Agent create

- **WHEN** a principal of the kind `agent` sends a create
- **THEN** the server answers `403` with `changeorder.agent-denied`, stores nothing, and writes one denial entry

#### Scenario: Replay with the same key

- **WHEN** a person sends the same create two times with the same `Idempotency-Key`
- **THEN** the server answers the first answer two times, and stores one change order

### Requirement: Read only what the caller can read

The system SHALL answer a get of a change order with a unit that the caller cannot read with `changeorder:read` in the same way as an unknown ID, SHALL leave such change orders out of a list and count them in `leftOut`, and SHALL answer a list with a `unit` filter on an unreadable unit with no change order and `leftOut` 0.

#### Scenario: Get with one unreadable unit

- **WHEN** a person with `changeorder:read` on one of the two units of a change order sends a get
- **THEN** the server answers `404` with `changeorder.not-found`, the same answer as for an unknown ID

#### Scenario: List with one unreadable change order

- **WHEN** a person lists the change orders of `acme`, and can read each unit of one change order and one unit of a second one
- **THEN** the answer holds the first change order only, and `leftOut` is 1

#### Scenario: Unit filter on a unit that the person cannot read

- **WHEN** a person lists the change orders of `acme` with the `unit` filter on a unit that the person cannot read with `changeorder:read`
- **THEN** the answer holds no change order, `leftOut` is 0, the answer has no `nextPageToken`, and the server writes one denial entry

#### Scenario: Page size above the limit

- **WHEN** a person lists with `pageSize` 101
- **THEN** the server answers `400` with `changeorder.invalid`, and the message names `pageSize`

### Requirement: Close by an author with a reason

The system SHALL close a change order on `POST /api/dustpan/v1/namespaces/{namespace}/change-orders/{id}/close` only for an author with `changeorder:author` on each unit, SHALL require a reason, and SHALL write one audit entry with the reason in its field `reason`.

#### Scenario: Close by the creator

- **WHEN** the creator sends a close with a reason and the current version
- **THEN** the server answers `200` with the change order in `closed`, and the audit log has one entry with the reason

#### Scenario: Close by another person

- **WHEN** a person who is not an author, with `changeorder:author` on each unit, sends a close
- **THEN** the server answers `403` with `changeorder.not-author`, and the change order does not change

#### Scenario: Close with no reason

- **WHEN** the creator sends a close with an empty reason
- **THEN** the server answers `400` with `changeorder.reason-required`, and the change order does not change

#### Scenario: Close with a stale version

- **WHEN** the creator sends a close with a version that is not the current version
- **THEN** the server answers `409` with `changeorder.conflict`, and the change order does not change

### Requirement: Expiry of idle change orders

The system SHALL run the schedule `changeorder.reconcile` each hour, SHALL end each change order that is not terminal and saw no write for 30 days `expired`, SHALL write one audit entry for each expiry with the instance as the subject, and SHALL show the effective timeout in `idleTimeoutSeconds` and the time of the expiry in `expiresAt` of each answer.

#### Scenario: Effective timeout in each answer

- **WHEN** a person gets a change order in `planning`
- **THEN** the answer has `idleTimeoutSeconds` 2592000 and `expiresAt` 30 days after `updatedAt`, and a change order in a terminal state has an empty `expiresAt`

#### Scenario: Idle for 31 days

- **WHEN** the schedule runs and a change order in `planning` saw its last write 31 days ago
- **THEN** the change order ends `expired`, and the audit log has one entry with the action `changeorder:author` and the idle time

#### Scenario: Recent write

- **WHEN** the schedule runs and a change order saw its last write 29 days ago
- **THEN** the change order does not change, and the run goes on with the next change order

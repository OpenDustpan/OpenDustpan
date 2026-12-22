## ADDED Requirements

### Requirement: Operation of an event

The server SHALL start at most one durable operation for an accepted delivery whose kind of event has a consumer, in the same atomic step as its receipt. The start key of the operation SHALL hold the SHA-256 of the signed body, and SHALL NOT hold a value from a header. The input of the operation SHALL hold IDs and hashes only.

#### Scenario: Event with a consumer
- **WHEN** the server accepts a delivery of a kind of event that has a consumer
- **THEN** the store holds the receipt and one pending operation

#### Scenario: Event with no consumer
- **WHEN** the server accepts a delivery of a kind of event that has no consumer
- **THEN** the store holds the receipt and no operation

#### Scenario: Duplicate
- **WHEN** the server gets a delivery whose receipt it holds
- **THEN** no operation starts, and the delivery counts with the reason duplicate

#### Scenario: Replay after the receipt is gone
- **WHEN** a caller sends a signed body again with a new delivery ID, the store no longer holds its receipt, and the store still holds its operation
- **THEN** no second operation starts

#### Scenario: The operation cannot start
- **WHEN** the plan or the start of the operation fails
- **THEN** the store holds no receipt and no operation, the delivery counts with the reason other, and a redelivery of the same event is not a duplicate

#### Scenario: Receipts at the bound
- **WHEN** the table of receipts is full
- **THEN** the store holds no receipt and no operation of the delivery

#### Scenario: Input that is not a hint
- **WHEN** an operation reads an input that has an unknown field, a missing field or more than one value
- **THEN** the read fails and the operation names no object

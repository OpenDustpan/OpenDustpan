# pulumi-event-batch Specification

## Purpose
The store writes the engine events of a Pulumi update in batches. This capability covers how many statements one batch needs and how the store treats a sequence that it already has. It does not cover the limits of a batch, which the service checks.

## Requirements

### Requirement: The events of one batch use one insert

The store SHALL write the events of one batch with one statement for each 100 rows or less, and it SHALL skip an event whose sequence the update already has.

#### Scenario: A large batch
- **WHEN** Developer sends a batch of 1000 events for a running update on PostgreSQL.
- **THEN** The request uses at most 11 round trips plus the shared reads of the gates.

#### Scenario: A retried batch
- **WHEN** Developer sends a batch that holds a sequence that the update already has.
- **THEN** The store keeps the first row of that sequence and stores the other rows.

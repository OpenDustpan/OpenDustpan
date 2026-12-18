# outage-503-shape Specification

## Purpose
The outage 503 shape capability covers how the server answers while the store is unavailable: the ready probe answers 503 with Retry-After, the live probe stays green, and the server keeps a logic error apart from an outage.

## Requirements

### Requirement: ready-503-during-outage

When the store is unavailable, the server SHALL answer GET /health/ready with 503 and Retry-After 5 seconds.

#### Scenario: Database stopped
- **WHEN** PostgreSQL is stopped and GET /health/ready arrives
- **THEN** the instance answers 503 with Retry-After 5 seconds within 5 seconds

### Requirement: live-stays-green

While the store is unavailable, the server SHALL answer GET /health/live with 204 without a store check.

#### Scenario: Database stopped
- **WHEN** PostgreSQL is stopped and GET /health/live arrives
- **THEN** the instance answers 204 without a store check

### Requirement: outage-discrimination

When the store returns a constraint error or a client context cancel, the server SHALL keep the logic error and send no outage answer.

#### Scenario: Constraint error
- **WHEN** the store returns a constraint error while PostgreSQL runs
- **THEN** the adapter keeps the logic error and never sends 503

### Requirement: ready-means-routes-work

When GET /health/ready answers 200 after an outage, the next API request that reads the database SHALL NOT answer 503 `namespace.unavailable` because of a connection of the old session.

#### Scenario: Request after the recovery
- **WHEN** the database returns after an outage and GET /health/ready answers 200
- **THEN** the next GET of a route that reads the database answers 200

### Requirement: outage-log-names-the-cause

A log line of a failure that the outage causes SHALL name the outage with a fixed class or flag and SHALL NOT hold driver text.

#### Scenario: Claim fails during the outage
- **WHEN** a durable operation claim fails because the database does not answer
- **THEN** the log line has the error class `database_unavailable`

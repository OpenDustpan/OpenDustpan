## ADDED Requirements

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

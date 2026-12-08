## ADDED Requirements

### Requirement: expired-grant-denies

When a grant holds expiresAt in the past, the server SHALL give no access from that grant.

#### Scenario: past expiry
- **WHEN** a grant holds expiresAt in the past
- **THEN** the check treats the grant as absent and the access review shows its expiry as the end time

### Requirement: check-independent-of-sweep

When a grant passes expiresAt, the server SHALL deny it at check time even before the sweep marks it.

#### Scenario: check before sweep
- **WHEN** a caller uses a grant past expiresAt before the sweep runs
- **THEN** the call gets 403

### Requirement: grant-expiry-sweep

When a grant passes expiresAt, the server SHALL end the grant with its expiry as the end time and keep the row.

#### Scenario: sweep marks past grants
- **WHEN** the leased sweep runs after a grant passes expiresAt
- **THEN** the grant is revoked by the housekeeping principal with its expiresAt as the end time

### Requirement: sweep-lease-audit

While the grant-expiry sweep runs, the server SHALL hold one job lease and write one audit entry for each run that ends grants.

#### Scenario: one sweep run
- **WHEN** two sweep workers start at the same time
- **THEN** only one worker marks rows and the audit log holds one entry

### Requirement: sweep-needs-own-grant

Before the grant-expiry sweep ends a grant, the server SHALL check that the housekeeping principal of grant expiry holds the action `server:expire-grants` on `@server`, through a stored grant of the role `housekeeping-grant-expiry`.

#### Scenario: sweep grant revoked
- **WHEN** an administrator revokes the `@server` grant of the role `housekeeping-grant-expiry` and the sweep runs after a grant passes expiresAt
- **THEN** the sweep ends no grant, the access check still denies the expired grant, and the server records the denied decision

### Requirement: history-end

When a caller exports the grant history, the server SHALL show the expiry time as the end time of an expired grant.

#### Scenario: history export
- **WHEN** a caller exports history across the expiry time
- **THEN** the row shows the expiry time as the end time

### Requirement: group-grant-expiry

When a grant to a group holds expiresAt in the past, the server SHALL give no access from that grant.

#### Scenario: expired group grant
- **WHEN** a group grant holds expiresAt in the past
- **THEN** the member gets no access from that grant

### Requirement: expiry-bounds

When a caller creates a grant with expiresAt, the server SHALL accept it only when it is later than the server time and at most 366 days after it.

#### Scenario: expiry out of bounds
- **WHEN** a caller creates a grant with expiresAt in the past or more than 366 days ahead
- **THEN** the server answers 400 and stores no grant

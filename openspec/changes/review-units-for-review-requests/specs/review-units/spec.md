## ADDED Requirements

### Requirement: Setting of review units

The namespace setting `reviewUnits` SHALL turn review units on. When `enabled` is `true`, `timeToLive` and `afterDestroy` SHALL be required and SHALL have no default.

#### Scenario: Turn on without afterDestroy
- **WHEN** a principal with `namespace:manage` sets `enabled` to `true` with no `afterDestroy`
- **THEN** the server refuses with 422 after-destroy required, names the two values, and stores nothing

#### Scenario: Turn on past the maximum
- **WHEN** a principal sets `timeToLive` past the namespace maximum `ephemeralTimeToLive`
- **THEN** the server refuses with 422 time-to-live past maximum and names the maximum

#### Scenario: Turn on without a runner pool
- **WHEN** a principal turns review units on in a namespace with no runner pool for jobs
- **THEN** the server refuses with 409 `runner.pool-required`

### Requirement: Review unit on open

When a review request opens with review units on, the server SHALL start one unit of the origin `review-request` for each matched source unit. The unit uses the code of the source unit at the head SHA.

#### Scenario: Review request opens
- **WHEN** a review request opens on the repository of the code location of a source unit, and review units are on
- **THEN** the server starts one unit of the origin `review-request` at the head SHA, stores the link record, and writes an audit entry

#### Scenario: Setting off
- **WHEN** a review request opens and review units are off
- **THEN** the server starts no unit

### Requirement: No review unit for a fork

If the head repository is not the repository of the source unit, then the server SHALL start no unit. It SHALL write an audit entry with the reason fork-head.

#### Scenario: Fork review request
- **WHEN** a review request comes from a fork
- **THEN** no unit starts and the audit entry has the reason fork-head

#### Scenario: Forge read fails
- **WHEN** the server cannot read the review request from the forge
- **THEN** no unit starts and the audit entry has the reason forge-unavailable

### Requirement: Limit of open review units

When a namespace has 20 open review units, the server SHALL start no more and SHALL record the reason limit.

#### Scenario: Twenty-first review request
- **WHEN** a 21st review request opens in the namespace
- **THEN** no unit starts and the reason is limit

### Requirement: Update on push

When a push reaches a review request with a review unit, the server SHALL record the new head SHA. It SHALL start a plan of the review unit at that SHA, with the source kind forge.

#### Scenario: Push plans the review unit
- **WHEN** a push reaches the review request
- **THEN** the link record holds the new head SHA and a plan of the review unit starts at that SHA

### Requirement: Credentials of a review unit plan

The plan of a review unit SHALL open only the read entries of its source unit that carry the flag "allowed for untrusted previews". It SHALL open no write entry and no entry with no access.

#### Scenario: Write entry never reaches the plan
- **WHEN** the source unit has a write entry and a flagged read entry
- **THEN** the plan opens the flagged read entry only

#### Scenario: Entry with no access never reaches the plan
- **WHEN** the source unit has a static secret with no access, shown as `read+write (default)`
- **THEN** the plan does not open that entry

#### Scenario: Unflagged entry without a preview approval
- **WHEN** the source unit has an unflagged read entry and no preview approval exists for the head SHA
- **THEN** the plan does not open that entry

#### Scenario: Setting none
- **WHEN** `reviewRequestPlans.profiles` is `none`
- **THEN** the plan opens no entry

### Requirement: End on close

When a review request closes or merges, the server SHALL end its review units through the end call, with the reason. It SHALL write an audit entry for each.

#### Scenario: Close
- **WHEN** a review request closes
- **THEN** each of its review units goes to the destroy path with the reason review-request-closed

#### Scenario: Merge
- **WHEN** a review request merges
- **THEN** each of its review units goes to the destroy path with the reason review-request-merged

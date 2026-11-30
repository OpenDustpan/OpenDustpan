# quota-counter Specification

## Purpose
The quota counter limits how much of a quota key a principal may reserve, record and settle. This capability covers the PostgreSQL counter and its match with the SQLite counter. It does not cover the quota limits, the checks that name each key, or the quota routes.

## Requirements

### Requirement: postgres-quota-counter

When the server runs on PostgreSQL, the quota counter SHALL pass the same conformance suite as the SQLite counter, and SHALL refuse a reservation key that no check covers.

#### Scenario: the suite on PostgreSQL
- **WHEN** the quota conformance suite runs against the PostgreSQL store
- **THEN** every case passes, the case of a reservation key without a check included

### Requirement: reserve-within-limit

When Reserve runs for a key within max, the server SHALL store the reservation in the same transaction as the guarded write.

#### Scenario: reserve over max is refused
- **WHEN** Reserve runs when usage plus one exceeds max
- **THEN** the server returns quota.ErrExceeded and stores no reservation

#### Scenario: first use of a key succeeds
- **WHEN** Reserve runs for a key with no stored count and max at least one
- **THEN** the server creates the key row and stores the reservation

### Requirement: settled-plus-reserved-usage

When Reserve runs on a units key, the server SHALL count settled units plus open reservations as usage.

#### Scenario: settled plus reserved counts together
- **WHEN** Reserve runs on a units key with max 5 in one namespace scope, 3 settled units and 1 open reservation
- **THEN** Reserve succeeds for a fifth unit and is refused with quota.ErrExceeded for a sixth unit

#### Scenario: destroy lowers settled
- **WHEN** a destroy revision ends applied
- **THEN** settled usage drops by one and a later Reserve succeeds

#### Scenario: lower max refuses without a change
- **WHEN** Reserve runs with a max below current usage
- **THEN** Reserve returns quota.ErrExceeded and changes no row

### Requirement: atomic-record

When Record runs with checks where one requests limit fails, the server SHALL store no submit for any key of the checks.

#### Scenario: one failing check stores nothing
- **WHEN** Record runs with checks where one requests limit fails
- **THEN** the server stores no submit for any key

#### Scenario: empty checks store nothing
- **WHEN** Record runs with no checks
- **THEN** the server returns success and stores no submit

#### Scenario: repeated key counts once
- **WHEN** Record runs with one key named twice in the checks within limit
- **THEN** the server stores one submit for the repeated key

### Requirement: requests-window

When Record runs, the server SHALL count only submits inside the last window of each requests rule.

#### Scenario: old submits stop counting
- **WHEN** Record runs after submits older than the window filled the limit
- **THEN** Record succeeds and stores one new submit for the key

#### Scenario: in-window submits count
- **WHEN** Record runs while in-window submits already reach max
- **THEN** the server returns quota.ErrExceeded and stores no submit

#### Scenario: expired reservations do not count and their rows stay
- **WHEN** Reserve runs while expired reservations exist for the key
- **THEN** usage excludes them, and each expired row stays until a release or the reconcile

#### Scenario: release of an expired reservation is idempotent
- **WHEN** release runs for a reservation past its endsAt, and runs again
- **THEN** both calls return no error, and usage does not change

#### Scenario: Record deletes no submit row
- **WHEN** Record runs while submits older than the window exist for the key
- **THEN** those rows stay, and they do not count

### Requirement: concurrent-reserve

While two Reserve calls run at the same time on one key, the server SHALL keep the stored count at or below max.

#### Scenario: two concurrent reserves keep max
- **WHEN** two Reserve calls run at the same time on one key with max 1 and usage 0
- **THEN** 1 reservation exists for the key with max 1 in one namespace scope and the loser gets quota.ErrExceeded or a retryable store error

#### Scenario: concurrent multi-key reserves within limit both succeed
- **WHEN** two reserves run at the same time on the same two keys in opposite order within limit
- **THEN** both reserves succeed with each key stored once

#### Scenario: concurrent multi-key reserves over limit refuse one
- **WHEN** two reserves run at the same time on the same two keys where only one fits
- **THEN** one reserve succeeds and the other gets quota.ErrExceeded with no partial key stored

### Requirement: fence-check

When the namespace fence is stale, the server SHALL refuse Reserve and Record without a store change.

#### Scenario: stale fence stores nothing
- **WHEN** Reserve or Record runs with a stale namespace fence
- **THEN** the server returns a fence error and stores no reservation or submit

### Requirement: reservation-lifecycle

When a reservation is released, expires, settles, or gets a new end time, the server SHALL update usage in the same transaction.

#### Scenario: released reservation frees the slot
- **WHEN** a reservation is released
- **THEN** usage drops by one and a repeat release succeeds without a change

#### Scenario: expired reservation does not count
- **WHEN** a reservation passes its endsAt
- **THEN** usage excludes it and Record and Reserve ignore it

#### Scenario: settled reservation moves to settled
- **WHEN** a revision ends applied
- **THEN** reserved usage drops by one, settled usage rises by one, and a repeat settle succeeds without a change

#### Scenario: set end moves expiry
- **WHEN** SetEnd runs for a reservation
- **THEN** the new endsAt controls expiry

#### Scenario: release or settle of an unknown reservation is ErrNotFound
- **WHEN** release or settle runs for a reservation ID that the counter has no row for
- **THEN** the counter returns an error that wraps `quota.ErrNotFound` and changes no row

#### Scenario: release of a settled or settle of a released reservation is ErrEnded
- **WHEN** release runs for a settled reservation, or settle runs for a released reservation
- **THEN** the counter returns an error that wraps `quota.ErrEnded` and changes no row

#### Scenario: a repeat release or settle changes nothing
- **WHEN** release runs again for a released reservation, or settle runs again for a settled reservation
- **THEN** the counter returns no error and changes no row

### Requirement: rollback-stores-nothing

If the guarded transaction rolls back, then the server SHALL store no reservation or submit from it.

#### Scenario: rolled back reserve leaves no count
- **WHEN** the guarded transaction rolls back after Reserve
- **THEN** usage is unchanged and no reservation row remains

### Requirement: reserve-keys-are-checked

When Reserve receives a reservation with a key that is not the key of one of its checks, the server SHALL refuse the reservation with `quota.ErrInvalid` and store nothing.

#### Scenario: a key without a check
- **WHEN** Reserve runs with a reservation of two keys and checks for one of them
- **THEN** the counter returns an error that wraps `quota.ErrInvalid`, stores no reservation, and changes no usage

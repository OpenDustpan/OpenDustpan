# profile-sessions Specification

## Purpose
The principal that opened a profile reads the values of its session until the session ends. This spec covers the read of all values or of one path, the sweep of ended sessions, and the rule that no backup holds a session. It does not cover the open of a profile, which `profile-open` covers.

## Requirements

### Requirement: Read a session

When the principal that opened a live session reads it, the server SHALL check profile:open again on each profile that the open read, and answer the values of the open, or one path.

#### Scenario: Live session
- **WHEN** the same principal reads a live session
- **THEN** the server answers the values and writes no audit entry, because the open wrote one

#### Scenario: One path
- **WHEN** the same principal reads one path of a live session
- **THEN** the server answers that value only, and answers 404 for a path that the session does not hold

#### Scenario: Other principal
- **WHEN** another principal with profile:open on the namespace reads the session ID
- **THEN** the server answers 404 with no value and the session stays

#### Scenario: Ended session
- **WHEN** a principal with profile:open on the namespace reads a session after its end time
- **THEN** the server answers 404 with no value

#### Scenario: No session and no grant on the namespace
- **WHEN** a principal without profile:open on the namespace reads an ended session, an unknown session or a session of another principal
- **THEN** the server answers 403 with no value, so the answer does not tell whether the session exists

#### Scenario: After revoke
- **WHEN** the principal lost profile:open on the profile, or on one profile that the open read, and reads its session
- **THEN** the server answers 403 and deletes the session

#### Scenario: Store error
- **WHEN** the store fails during a read
- **THEN** the server answers 500 with no value and keeps the session

### Requirement: Sweep ended sessions

When a session has ended, the server SHALL delete it from the store.

#### Scenario: Sweep
- **WHEN** a session has ended and the sweep runs
- **THEN** the sweep deletes it and keeps each live session

### Requirement: Keep sessions out of backups

While sessions live, the backup of the installation SHALL hold no session, and a restore SHALL empty the table.

#### Scenario: Backup
- **WHEN** a backup runs while sessions live
- **THEN** the backup holds no session

#### Scenario: Restore
- **WHEN** a restore runs
- **THEN** the table of sessions is empty after it

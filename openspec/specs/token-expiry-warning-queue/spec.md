# token-expiry-warning-queue Specification

## Purpose
The server finds each active personal access token that expires in 14 days or less and records one warning for its owner in the notification outbox, at 14 days and again at 3 days. The record holds no secret. The job runs with a stored grant, and a run without the grant is audited. The server sends no email for these warnings: no part of the server delivers this notification type yet.

## Requirements

### Requirement: warning-notification-per-token-and-level

The server SHALL append one notification of the type `token.expiry-warning` to the owner of each active personal access token that is in a warning level. It SHALL append it for the current level only, and once for each token, level and expiry time.

#### Scenario: soon level
- **WHEN** a personal token expires in 13 days and the job runs
- **THEN** one notification with the level soon and the owner as recipient is stored

#### Scenario: imminent level
- **WHEN** the same token expires in 2 days and the job runs
- **THEN** one notification with the level imminent is stored, and the earlier one is not repeated

#### Scenario: new token in the last days
- **WHEN** a person makes a token that expires in 2 days and the job runs
- **THEN** one notification with the level imminent is stored, and none with the level soon

#### Scenario: repeat run
- **WHEN** the job runs twice, or on two instances, with the same state
- **THEN** one notification for the token and level exists

#### Scenario: rotation
- **WHEN** a rotation moves the expiry of the token
- **THEN** the next warning has a new dedupe key, and the old token gets no more warnings

### Requirement: no-warning-for-ended-or-other-tokens

The server SHALL NOT append a warning for an expired, revoked or disabled token, for a token of a disabled owner, or for a token that is not a personal token.

#### Scenario: ended token
- **WHEN** a token is revoked and the job runs
- **THEN** no notification is stored for it

#### Scenario: token ended during a run
- **WHEN** a token is revoked or rotated after the running job read it
- **THEN** that run can still store one notification for it, and no later run stores one

#### Scenario: service token
- **WHEN** a service token expires in 2 days and the job runs
- **THEN** no `token.expiry-warning` is stored for it

### Requirement: warning-holds-no-secret

The notification SHALL hold only the token ID, the token name, the expiry time and the level, and SHALL NOT hold the secret, the digest or a prefix of the secret.

#### Scenario: hostile name
- **WHEN** the token name holds CR, LF and 1000 characters
- **THEN** the stored text is cut to the bounds and holds no line break

### Requirement: warning-job-needs-its-grant

The server SHALL run the job as the principal `housekeeping:token-sweep`, and SHALL check `server:manage-token-policy` on the installation before the scan and before each write. If the check denies, then the server SHALL read no more tokens, write no more warnings and write one audit entry with the outcome denied.

#### Scenario: revoked grant
- **WHEN** the housekeeping principal has no grant with the action and the job runs
- **THEN** no notification is stored, and one audit entry with the action `token:expiry-warning` and the outcome denied is stored

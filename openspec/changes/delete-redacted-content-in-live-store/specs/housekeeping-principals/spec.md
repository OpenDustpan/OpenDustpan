## ADDED Requirements

### Requirement: The delete of redacted content has its own principal

The server SHALL delete the blobs of a redaction as the principal `housekeeping:history-shred`, with a stored grant of the role `housekeeping-history-shred` on each namespace. The role SHALL hold the action `history:shred` and no other action. The server SHALL write this grant in the transaction of each namespace creation.

#### Scenario: Role of the delete
- **WHEN** an operator reads the role `housekeeping-history-shred`
- **THEN** the role holds `history:shred` and no other action

#### Scenario: A revoked grant
- **WHEN** an operator revokes the grant on a namespace
- **THEN** the server deletes no blob of that namespace, the reason is `not-allowed`, and the audit log has an entry with the outcome denied

## MODIFIED Requirements

### Requirement: Each namespace gets the grants of the housekeeping principals that act inside it

The server SHALL write, in the transaction of each namespace creation, one stored grant on the new namespace for each housekeeping role that acts inside a namespace, with the server as the creator and the creation time, and SHALL write an audit entry for each grant in the chain of the namespace.

#### Scenario: New namespace
- **WHEN** an operator creates a namespace
- **THEN** the namespace has one stored grant of each of the roles `housekeeping-agent-run-reaper`, `housekeeping-history-retention`, `housekeeping-history-shred`, `housekeeping-issuer-rotation`, `housekeeping-job-reconcile`, `housekeeping-profile-purge`, `housekeeping-saved-view-cleanup` and `housekeeping-write-back-cleanup`, each with a creator and a time

#### Scenario: Each new grant has an audit entry
- **WHEN** an operator creates a namespace
- **THEN** the audit chain of the namespace has one entry for each of the eight stored grants, and each entry names the role, the namespace, the server as the actor and the time of the grant

#### Scenario: Revoked grant stays revoked
- **WHEN** an operator revokes one of these grants and then creates another namespace
- **THEN** the revoked grant stays revoked and the new namespace has its own grant of each role

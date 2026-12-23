## MODIFIED Requirements

### Requirement: Each namespace gets the grants of the housekeeping principals that act inside it

The server SHALL write, in the transaction of each namespace creation, one stored grant on the new namespace for each housekeeping role that acts inside a namespace, with the server as the creator and the creation time, and SHALL write an audit entry for each grant in the chain of the namespace.

#### Scenario: New namespace
- **WHEN** an operator creates a namespace
- **THEN** the namespace has one stored grant of each of the roles `housekeeping-agent-run-reaper`, `housekeeping-history-retention`, `housekeeping-issuer-rotation`, `housekeeping-job-reconcile`, `housekeeping-profile-purge`, `housekeeping-saved-view-cleanup` and `housekeeping-write-back-cleanup`, each with a creator and a time

#### Scenario: Revoked grant stays revoked
- **WHEN** an operator revokes one of these grants and then creates another namespace
- **THEN** the revoked grant stays revoked and the new namespace has its own seven grants

## ADDED Requirements

### Requirement: The cleanup of a write-back has its own principal

The server SHALL clean up after a write-back job as the principal `housekeeping:write-back-cleanup`, and SHALL authorize each look at the Git host with the action `job:clean-up` on the unit of the job. The principal SHALL hold no other action.

#### Scenario: Revoked cleanup grant
- **WHEN** the grant of the role `housekeeping-write-back-cleanup` on a namespace is revoked and a write-back job of the namespace is canceled
- **THEN** the review request and the branch stay, the job says that the principal may not do the cleanup, and the audit log has a denial that names `job:clean-up`

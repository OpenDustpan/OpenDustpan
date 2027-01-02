## ADDED Requirements

### Requirement: Change order expiry has its own principal and action

The server SHALL make the built-in service principal `housekeeping:changeorder-expiry` at install. Its namespace role `housekeeping-changeorder-expiry` SHALL hold `changeorder:expire` and no other action. The server SHALL write the stored grant in each namespace-creation transaction, and an operator SHALL be able to list, audit, and revoke it.

#### Scenario: Role of change order expiry
- **WHEN** an operator reads the role `housekeeping-changeorder-expiry`
- **THEN** the role holds `changeorder:expire` and no other action, and no non-housekeeping built-in role holds that action

#### Scenario: Revoked grant
- **WHEN** an operator revokes the grant on a namespace
- **THEN** the next reconcile refuses expiry in that namespace and writes a `denied` audit entry with subject `housekeeping:changeorder-expiry`

## MODIFIED Requirements

### Requirement: Each namespace gets the grants of the housekeeping principals that act inside it

The server SHALL write, in the transaction of each namespace creation, one stored grant on the new namespace for each housekeeping role that acts inside a namespace, with the server as the creator and the creation time, and SHALL write an audit entry for each grant in the chain of the namespace.

#### Scenario: New namespace
- **WHEN** an operator creates a namespace
- **THEN** the namespace has one stored grant of each of the roles `housekeeping-agent-run-reaper`, `housekeeping-changeorder-expiry`, `housekeeping-history-retention`, `housekeeping-issuer-rotation`, `housekeeping-item-key-cleanup`, `housekeeping-job-reconcile`, `housekeeping-profile-purge`, `housekeeping-saved-view-cleanup` and `housekeeping-write-back-cleanup`, each with a creator and a time

#### Scenario: Revoked grant stays revoked
- **WHEN** an operator revokes one of these grants and then creates another namespace
- **THEN** the revoked grant stays revoked and the new namespace has its own nine grants

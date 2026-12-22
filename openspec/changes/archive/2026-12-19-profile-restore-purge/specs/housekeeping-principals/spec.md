## MODIFIED Requirements

### Requirement: Each namespace gets the grants of the housekeeping principals that act inside it

The server SHALL write, in the transaction of each namespace creation, one stored grant on the new namespace for each housekeeping role that acts inside a namespace, with the server as the creator and the creation time, and SHALL write an audit entry for each grant in the chain of the namespace.

#### Scenario: New namespace
- **WHEN** an operator creates a namespace
- **THEN** the namespace has one stored grant of each of the roles `housekeeping-agent-run-reaper`, `housekeeping-history-retention`, `housekeeping-issuer-rotation`, `housekeeping-job-reconcile`, `housekeeping-profile-purge` and `housekeeping-saved-view-cleanup`, each with a creator and a time

#### Scenario: Revoked grant stays revoked
- **WHEN** an operator revokes one of these grants and then creates another namespace
- **THEN** the revoked grant stays revoked and the new namespace has its own six grants

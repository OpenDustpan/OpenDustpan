## ADDED Requirements

### Requirement: A housekeeping principal is never a member of a group

The server SHALL refuse to add a housekeeping principal to a group. A principal is a housekeeping principal when its ID starts with `prn-housekeeping-` or its subject starts with `housekeeping:`, in any case. The route, the principal service and the store SHALL each refuse alone, and each refusal of a member add SHALL leave one denied audit entry on the membership. The claims transaction of the store, the staged check of a restore and the authorizer SHALL refuse or ignore such a membership too.

#### Scenario: An operator adds a housekeeping principal to a group
- **WHEN** a caller sends `POST /api/server/groups/{id}/members` with the ID of a housekeeping principal
- **THEN** the answer is `400` with the code `principal.reserved-subject`, the group has no new member, and the audit log holds one denied entry on the membership.

#### Scenario: A caller of the service skips the route
- **WHEN** a caller calls the principal service to add a housekeeping principal to a group
- **THEN** the service refuses before the store write and writes one denied entry with the cause "a housekeeping principal holds no membership".

#### Scenario: A caller of the store skips the service
- **WHEN** a caller asks the store to add a housekeeping principal to a group, with a check that allows it
- **THEN** the store refuses the write in its transaction, writes no membership and no audit entry, and the service writes the denied entry.

#### Scenario: A directory claim names a housekeeping principal
- **WHEN** a caller of the claims transaction of the store asks to add a housekeeping principal to a group
- **THEN** the store refuses the write in its transaction and writes no membership.

#### Scenario: A backup holds a membership of a housekeeping principal
- **WHEN** a restore stages a backup that holds a current or removed membership of a housekeeping principal
- **THEN** the restore stops with the corrupt backup error and writes no row.

#### Scenario: The data holds a membership of a housekeeping principal
- **WHEN** a housekeeping principal calls the server and the store names a group of the principal
- **THEN** the authorizer drops the group and the principal holds only the grants of its purpose.

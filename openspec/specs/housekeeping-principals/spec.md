# housekeeping-principals Specification

## Purpose
Each housekeeping purpose of the server exists as a named principal with stored grants that an operator can list and read.

## Requirements

### Requirement: One principal for each housekeeping purpose

The server SHALL make one built-in service principal for each housekeeping purpose at the install. The stored grants of these principals, their creator, their install time and their audit entries are the requirement "The install records its grants" of the change `housekeeping-install-grants-audit`.

#### Scenario: Listed after the install
- **WHEN** an operator lists the principals of a new installation
- **THEN** each housekeeping purpose has one principal of kind `service` and source `builtin`, and each has its stored grants

### Requirement: Each namespace gets the grants of the housekeeping principals that act inside it

The server SHALL write, in the transaction of each namespace creation, one stored grant on the new namespace for each housekeeping role that acts inside a namespace, with the server as the creator and the creation time, and SHALL write an audit entry for each grant in the chain of the namespace.

#### Scenario: New namespace
- **WHEN** an operator creates a namespace
- **THEN** the namespace has one stored grant of each of the roles `housekeeping-agent-run-reaper`, `housekeeping-history-retention`, `housekeeping-issuer-rotation`, `housekeeping-job-reconcile` and `housekeeping-saved-view-cleanup`, each with a creator and a time

#### Scenario: Revoked grant stays revoked
- **WHEN** an operator revokes one of these grants and then creates another namespace
- **THEN** the revoked grant stays revoked and the new namespace has its own five grants

### Requirement: No role granted on the installation holds a namespace action

The server SHALL NOT give any role that a housekeeping principal holds on `@server` an action that acts inside a namespace, and the purpose `agent-reaper` SHALL hold the role `housekeeping-agent-reveal-sweep` on `@server` and the role `housekeeping-agent-run-reaper` on each namespace.

#### Scenario: Revoke of the namespace grant
- **WHEN** an operator revokes the grant of `housekeeping-agent-run-reaper` on a namespace
- **THEN** the action `namespace:manage-agent-runs` is denied for `housekeeping:agent-reaper` on that namespace, and `server:sweep-agent-reveals` stays allowed on `@server`

#### Scenario: Roles on the installation
- **WHEN** the roles that the install grants on `@server` are listed
- **THEN** none of them holds an action of a namespace area

### Requirement: A site administrator can revoke a grant of a built-in principal

The server SHALL allow the revoke of a grant whose holder has the source `builtin` to a caller that holds `server:manage-access` on `@server` (for a grant on a namespace: `namespace:manage-access` on that namespace), and SHALL NOT apply `checkEscalation` to that revoke.

The server SHALL allow a caller that holds the manage-access action on every object of the grants of a built-in principal to disable and enable that principal.

#### Scenario: Site administrator revokes a housekeeping grant
- **WHEN** a site administrator that is not the bootstrap administrator revokes the grant of `housekeeping-history-retention` on a namespace
- **THEN** the revoke succeeds, the grant is revoked and the audit log has an entry for it

#### Scenario: Caller with no manage-access action
- **WHEN** a caller that does not hold `server:manage-access` revokes a grant of a housekeeping principal on `@server`
- **THEN** the server answers 403 and writes the denial to the audit log

#### Scenario: Any other caller is denied the revoke
- **WHEN** any other caller revokes a grant whose holder has the source `builtin`
- **THEN** the server denies the revoke, fails closed, and writes the denial to the audit log

#### Scenario: Any other caller is denied the disable and the enable
- **WHEN** a caller that does not hold the manage-access action on every object of the grants of a built-in principal disables or enables that principal
- **THEN** the server denies the disable or the enable, and fails closed

#### Scenario: A create and a change keep the escalation check
- **WHEN** a caller creates or changes a grant
- **THEN** the server applies `checkEscalation` to the create or the change

#### Scenario: Holder that is not built in
- **WHEN** a caller revokes a grant of a principal with another source and does not hold every action of that grant
- **THEN** the server answers 403 with `ErrEscalation`, as before

### Requirement: Each sweep has its own narrow action

The server SHALL define one action for each of the sweeps of artifacts, blobs, checkpoints, name locks, temporary administrators and agent reveals, and the role of each purpose SHALL hold only the action of its sweep.

#### Scenario: Role of the artifact sweep
- **WHEN** an operator reads the role `housekeeping-artifact-sweep`
- **THEN** the role holds `server:sweep-artifacts` and no other action

### Requirement: The reconcile of jobs has its own action

The server SHALL define the action `job:reconcile`, and the role of the reconcile of jobs SHALL hold that action and no start action.

#### Scenario: Role of the reconcile
- **WHEN** an operator reads the role `housekeeping-job-reconcile`
- **THEN** the role holds `job:reconcile` and none of `unit:run-plan`, `unit:run-apply`, `unit:run-destroy`, `unit:write-back` and `job:cancel`

### Requirement: The principal list filters by source

The principal list SHALL keep only the principals of the source in the `source` query parameter, and SHALL count only those rows in its total and its cursor.

#### Scenario: Built-in principals
- **WHEN** an operator lists the principals with `kind=service&source=builtin`
- **THEN** the answer holds only the built-in principals, and the total counts only them

#### Scenario: Source that is not valid
- **WHEN** an operator lists the principals with a `source` that is not valid
- **THEN** the server answers 400

### Requirement: A restore keeps the housekeeping principals of the backup

A portable restore SHALL replace the housekeeping principals and grants of the new baseline with the principals and grants of the backup, so that a grant that was revoked before the backup is still revoked after the restore.

#### Scenario: Restore into a new installation
- **WHEN** an operator restores a portable backup into a new installation
- **THEN** each housekeeping purpose has one principal and the grants that the backup holds, and no row is twice in the installation

#### Scenario: Revoked grant
- **WHEN** an operator restores a backup in which a grant of a housekeeping principal was revoked
- **THEN** the grant is revoked after the restore

### Requirement: The install records its grants

The server SHALL write the stored grants of the housekeeping principals on `@server` at the install of an installation, once, in one transaction, with the server as the creator and the install time, and SHALL append one audit entry for each grant in the audit chain of `@server` in that transaction.

#### Scenario: Grants and entries after the install
- **WHEN** an operator starts a new installation and reads the access review and the audit log
- **THEN** each grant of a housekeeping principal on `@server` has the server as its creator and the install time (not 0), and the audit log has one entry for each of these grants

#### Scenario: A second start writes nothing
- **WHEN** an operator restarts the server of an installed installation
- **THEN** no second grant and no second audit entry exist

#### Scenario: A revoke stays revoked
- **WHEN** an operator revokes one of these grants and restarts the server
- **THEN** the grant is still revoked and the install does not write it again

#### Scenario: The install fails closed
- **WHEN** the store cannot write the grants or an audit entry
- **THEN** the transaction rolls back, no grant exists, and the server does not start

### Requirement: A restore keeps one set of install grants

A portable restore SHALL load the grants of the backup in place of the live grants, so that the restored installation holds each grant once, with the creator, the time and the revoke of the backup, and the install SHALL write no grant after the restore.

#### Scenario: Restore into an installed installation
- **WHEN** an operator restores a backup into an installation that already holds the install grants
- **THEN** each housekeeping grant on `@server` exists once, with the creator and time of the backup, and a grant that was revoked before the export is revoked

### Requirement: Each sweep is attributed

Each housekeeping run SHALL authorize its action through the stored grants of its principal, and each audit entry of the run SHALL name that principal.

#### Scenario: Artifact sweep
- **WHEN** the artifact sweep deletes an expired artifact
- **THEN** the audit entry names the housekeeping principal of the artifact sweep, never `@server`

#### Scenario: Operator reads the entry of a sweep in the audit API
- **WHEN** an operator reads the audit entry of a sweep with `GET /api/audit/entries` or `GET /api/audit/entries/{sequence}`
- **THEN** the `subject` of the entry is the housekeeping principal of that sweep, never `@server`

### Requirement: A revoke stops only its purpose

When an operator revokes the grant of one housekeeping principal, the server SHALL refuse only the work of that purpose, write a denial audit entry, and run the other purposes as before.

#### Scenario: Revoke the artifact sweep
- **WHEN** the grant of the artifact sweep principal is revoked
- **THEN** the next artifact sweep changes nothing and writes a denial, and the retention of history runs as before

### Requirement: The reconcile of jobs holds no start action

The reconcile of jobs SHALL authorize each change with the action `job:reconcile` on the unit of the job, and its principal SHALL hold no start action and no `job:cancel`.

#### Scenario: Reconcile principal asks for a start
- **WHEN** the principal of the reconcile asks the authorizer for `unit:run-plan` on a unit
- **THEN** the server denies the action

#### Scenario: Revoked reconcile grant
- **WHEN** the grant of `job:reconcile` of the reconcile principal is revoked
- **THEN** the next reconcile changes no job and writes a denial that names `job:reconcile`

### Requirement: Namespace purposes do not need the installation reach

The housekeeping purposes that act inside a namespace SHALL work through the stored grants on the namespace, also when the installation grant does not reach namespaces.

#### Scenario: Reach setting is false
- **WHEN** the installation grant does not reach namespaces (the setting `access.installationGrantsReachNamespaces` is `false`) and the retention of history runs on a namespace
- **THEN** the redaction is authorized by the grant on that namespace

### Requirement: Principal namespace is a foreign key

The store SHALL hold the namespace of a principal as a nullable column `namespace_id` with a foreign key to the stable ID of the namespaces table. A principal of the installation SHALL have a NULL namespace ID. A principal of a namespace SHALL hold the ID of a namespace that exists. The store SHALL refuse a row that holds another value, a namespace name included. The store SHALL refuse the delete of a namespace row that a principal names.

#### Scenario: Principal of a missing namespace

- **WHEN** a row is written to `principals` with a namespace ID that has no row in `namespaces`, or with the name of a namespace
- **THEN** the database refuses the row

#### Scenario: Principal of the installation

- **WHEN** a principal of the installation is created through the port
- **THEN** the stored namespace ID is NULL
- **AND** the principal reads back with an empty namespace

#### Scenario: Principal of a namespace

- **WHEN** a service principal of an existing namespace is created through the port
- **THEN** the principal reads back with that namespace

#### Scenario: Rename of a namespace

- **WHEN** a namespace that holds a principal is renamed
- **THEN** the principal reads back with the new name

#### Scenario: Name of a missing namespace

- **WHEN** a write of a principal names a namespace that does not exist
- **THEN** the write changes no principal, and no principal of the installation

#### Scenario: Delete of a namespace that holds a principal

- **WHEN** the row of a namespace that a principal names is deleted
- **THEN** the database refuses the delete

#### Scenario: Restore keeps a principal of an old namespace ID

- **WHEN** a restore keeps a principal whose namespace ID the staged backup does not hold, also when the backup holds a namespace of the same name
- **THEN** the restore stops with the access mismatch error

### Requirement: A refused housekeeping run is never silent

When the authorizer refuses a housekeeping run, the run SHALL write a denial audit entry. When it cannot write that entry, or cannot read the fence that the entry needs, it SHALL return that error with the refusal.

#### Scenario: Denial entry of the blob sweep cannot be written
- **WHEN** the authorizer refuses the blob sweep and the audit log refuses the denial entry
- **THEN** the sweep returns the refusal and the write error, and deletes no blob

#### Scenario: Fence of a reconcile denial cannot be read
- **WHEN** the authorizer refuses a change of the reconcile of jobs and the fence of the namespace cannot be read
- **THEN** the reconcile returns the refusal and the read error, and changes no job

### Requirement: The delete of expired state content needs the blob sweep grant

The delete of the content of expired pending state versions SHALL ask the authorizer for `server:sweep-blobs` on the installation, as the principal of the blob sweep, before it deletes a blob.

#### Scenario: Revoked blob sweep grant
- **WHEN** the grant of `server:sweep-blobs` of the blob sweep principal is revoked and a pending state version expires
- **THEN** the content of the version stays in the blob store and the server writes one denial entry that names the blob sweep principal

#### Scenario: No content to delete
- **WHEN** no expired version has content
- **THEN** the delete asks the authorizer nothing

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
- **THEN** the authorizer drops the group and the principal holds only the grants of its purpose.<<<<<<< ours

### Requirement: The remaining sweeps are attributed

The sweep of access tokens, the expiry of temporary administrators and the rotation of issuer keys SHALL authorize their action through the stored grants of their principals, and each audit entry of each run SHALL name that principal.

#### Scenario: Token sweep
- **WHEN** the sweep of access tokens ends an expired token
- **THEN** the audit entry names the housekeeping principal of the token sweep, never `@server`

### Requirement: No grant in code

The server SHALL decide each action of a housekeeping principal only from its stored grants of the roles of its purpose. No rule in code SHALL give an action to a housekeeping principal. The namespace service principal keeps its rule in code until the first trigger change removes it with the run-as principal that replaces it (design decision 3).

#### Scenario: Revoked grant
- **WHEN** the grant of the role `housekeeping-token-sweep` on `@server` is revoked and the token sweep runs
- **THEN** the server denies `server:manage-token-policy` to `housekeeping:token-sweep`, the sweep changes nothing, and the audit log has one entry with the outcome `denied` that names the principal and the action

#### Scenario: Stored grant out of purpose
- **WHEN** a stored grant of the role `site-administrator` on `@server` names `housekeeping:artifact-sweep`
- **THEN** the server denies `server:manage-access` to that principal

### Requirement: No sign-in as a housekeeping principal

The server SHALL refuse each credential that names a built-in housekeeping principal, and SHALL refuse a grant to it of a role that its purpose does not hold.

#### Scenario: Token for a housekeeping principal
- **WHEN** an administrator asks for an access token of a housekeeping principal
- **THEN** the server answers 403 `principal.housekeeping` and makes no token

#### Scenario: Grant out of purpose
- **WHEN** an administrator grants the role `admin` to the artifact sweep principal
- **THEN** the server answers 422 `access.grant-out-of-purpose` with the purpose `artifact-sweep` and stores no grant

### Requirement: The housekeeping principals are the ones that the code defines

A restore SHALL refuse a backup that holds a principal row with an ID that starts with `prn-housekeeping-`, or with the source `builtin`, that is not exactly the built-in row of one housekeeping purpose, and SHALL refuse a backup that lacks the row of a purpose. The refusal SHALL return `backup.ErrCorrupt` and change nothing.

#### Scenario: A person takes a housekeeping ID
- **WHEN** a backup holds `prn-housekeeping-history-retention` with the kind `person` and the source `oidc`
- **THEN** the restore is refused as corrupt and the installation is unchanged

#### Scenario: A built-in source with an unknown ID
- **WHEN** a backup holds a row with the source `builtin` and an ID that is not a housekeeping purpose
- **THEN** the restore is refused as corrupt

### Requirement: A namespace creation fails closed on a changed principal

The creation of a namespace SHALL read the principal row of each housekeeping grant in the same transaction and SHALL create no namespace and no grant when a row is missing or is not the built-in row of its purpose. The server SHALL write one audit entry with the outcome `denied` that names the principal.

#### Scenario: A row changed in the database
- **WHEN** the row `prn-housekeeping-history-retention` has the kind `person` and an operator creates a namespace
- **THEN** no namespace exists, no grant of the creation exists, and the audit log has a denied entry with that ID

### Requirement: A built-in principal cannot be made or deleted

The server SHALL refuse a subject that starts with `housekeeping:` in the creation of a principal, and SHALL refuse the delete of a principal with the source `builtin`, with the error `reserved subject`. A revoke of a grant of a housekeeping principal SHALL stay possible.

#### Scenario: Delete a built-in principal
- **WHEN** a person with `server:manage-principals` deletes `housekeeping:token-sweep`
- **THEN** the server answers `reserved subject` and the principal and its grants remain
||||||| original

=======

### Requirement: The housekeeping principals are the ones that the code defines

A restore SHALL refuse a backup that holds a principal row with an ID that starts with `prn-housekeeping-`, or with the source `builtin`, that is not exactly the built-in row of one housekeeping purpose, and SHALL refuse a backup that lacks the row of a purpose. The refusal SHALL return `backup.ErrCorrupt` and change nothing.

#### Scenario: A person takes a housekeeping ID
- **WHEN** a backup holds `prn-housekeeping-history-retention` with the kind `person` and the source `oidc`
- **THEN** the restore is refused as corrupt and the installation is unchanged

#### Scenario: A built-in source with an unknown ID
- **WHEN** a backup holds a row with the source `builtin` and an ID that is not a housekeeping purpose
- **THEN** the restore is refused as corrupt

### Requirement: A namespace creation fails closed on a changed principal

The creation of a namespace SHALL read the principal row of each housekeeping grant in the same transaction and SHALL create no namespace and no grant when a row is missing or is not the built-in row of its purpose. The server SHALL write one audit entry with the outcome `denied` that names the principal.

#### Scenario: A row changed in the database
- **WHEN** the row `prn-housekeeping-history-retention` has the kind `person` and an operator creates a namespace
- **THEN** no namespace exists, no grant of the creation exists, and the audit log has a denied entry with that ID

### Requirement: A built-in principal cannot be made or deleted

The server SHALL refuse a subject that starts with `housekeeping:` in the creation of a principal, and SHALL refuse the delete of a principal with the source `builtin`, with the error `reserved subject`. A revoke of a grant of a housekeeping principal SHALL stay possible.

#### Scenario: Delete a built-in principal
- **WHEN** a person with `server:manage-principals` deletes `housekeeping:token-sweep`
- **THEN** the server answers `reserved subject` and the principal and its grants remain
>>>>>>> theirs

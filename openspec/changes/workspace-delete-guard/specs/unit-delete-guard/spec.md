## ADDED Requirements

### Requirement: A forced delete of a workspace with resources needs unit:delete-forced

The server SHALL refuse `DELETE` of a workspace whose current state manages resources, or cannot be read, unless the caller holds `unit:delete-forced` on the workspace. A refusal SHALL answer `403`, delete nothing, and write a denied audit entry with the action `unit:delete-forced`. An accepted delete of such a workspace SHALL write its audit entry with that action.

#### Scenario: a maintainer
- **WHEN** a maintainer runs `tofu workspace delete -force` for a workspace with one managed resource
- **THEN** the server answers `403` with a message that names `unit:delete-forced`, the workspace stays, and the log holds a denied entry for `unit:delete-forced`

#### Scenario: an admin
- **WHEN** an admin runs the same command
- **THEN** the workspace is deleted and its audit entry has the action `unit:delete-forced`

#### Scenario: a workspace with no resources
- **WHEN** a caller with `unit:manage` only deletes a workspace with no state version, or with data sources only
- **THEN** the workspace is deleted and its audit entry has the action `unit:manage`

#### Scenario: an encrypted state
- **WHEN** a maintainer runs `tofu workspace delete -force` for a workspace whose state OpenTofu encrypted on the client
- **THEN** the server answers `403` and the workspace stays

### Requirement: A safe delete of a workspace refuses resources

`workspace.Service.SafeDelete` SHALL change nothing and return an error for a workspace whose current state manages resources, or cannot be read, for each caller. It SHALL refuse a workspace with followers in the transaction of the delete.

#### Scenario: a workspace with resources
- **WHEN** an admin calls the safe-delete route for a workspace with one managed resource
- **THEN** the answer is `409` with a detail that names no unit, and the workspace stays

#### Scenario: a state of an unknown shape
- **WHEN** the current state has no `resources` member, an entry with no `instances`, or an unknown version
- **THEN** the service refuses it as a state that it cannot read

#### Scenario: a follower at the same time
- **WHEN** a follower is added after the count and before the delete
- **THEN** the delete is refused, and the workspace stays

#### Scenario: an encrypted state
- **WHEN** the current state is encrypted on the client
- **THEN** the answer is `409`, and its detail says that the server cannot read the state

### Requirement: The delete applies to the state that was counted

The server SHALL delete a workspace only when its current state version is the one whose resources it counted.

#### Scenario: a run ends during the delete
- **WHEN** a new state version becomes current after the count and before the delete
- **THEN** the server answers `409`, and the workspace stays with its new state

### Requirement: The workspace document names can-force-delete

The server SHALL put the permission `can-force-delete` in each workspace document when it serves the safe-delete routes. The value SHALL be true when the caller holds `unit:manage` on the workspace, and false in any other case.

#### Scenario: a reader
- **WHEN** a caller with `unit:read` only reads the workspace
- **THEN** `can-force-delete` is present and false

#### Scenario: the cloud backend
- **WHEN** a person runs `tofu workspace delete` with no `-force` through the `cloud` block for an empty workspace
- **THEN** the `cloud` backend calls the safe-delete route, and never `DELETE`

#### Scenario: the remote backend
- **WHEN** a person runs `tofu workspace delete` with no `-force` through `backend "remote"` for an empty workspace
- **THEN** OpenTofu sends `DELETE`, and the workspace is deleted

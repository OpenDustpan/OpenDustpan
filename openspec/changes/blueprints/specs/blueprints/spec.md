## ADDED Requirements

### Requirement: Request unit

When a developer submits a valid Self-service request, the server SHALL make one unit in its collection and start one job.

#### Scenario: Valid request applies
- **WHEN** a developer submits a valid request
- **THEN** the server makes the unit and starts one job that a runner applies

### Requirement: Name the collection of the units

When an author publishes a blueprint that names a collection, the server SHALL check that the collection exists in the namespace of the blueprint and that the author can read it. If one of the two checks fails, then the server SHALL refuse the publish with one answer for both.

#### Scenario: Collection that the author can read
- **WHEN** an author publishes a blueprint with the ID of a collection that the author can read
- **THEN** the server stores the version, and the answer gives the ID and the name of the collection

#### Scenario: Collection that does not exist or is hidden
- **WHEN** an author publishes a blueprint with the ID of a collection that does not exist, that another namespace has, or that the author cannot read
- **THEN** the server refuses the publish with the code `self-service.blueprint-collection-not-found`, and the answer does not tell which case it is

#### Scenario: No collection
- **WHEN** an author publishes a blueprint with no collection
- **THEN** the server stores the version, and its description has the warning `no-collection`

#### Scenario: Read by a caller who cannot read the collection
- **WHEN** a caller reads a version and cannot read its collection
- **THEN** the answer has the ID of the collection and no name

### Requirement: Need the right to make the unit

When a requester submits a create, the server SHALL check that the requester has the action `collection:create-unit` on the collection of the blueprint. The server SHALL check it again when it makes the unit. If the check fails, then the server SHALL refuse the create, name the missing action and write the denial to the audit log.

#### Scenario: Requester with one of the two grants
- **WHEN** a requester with `self-service:request` on the blueprint and without `collection:create-unit` on its collection submits a create
- **THEN** the server makes no request and no unit, and the refusal names `collection:create-unit`

#### Scenario: Requester who cannot read the collection
- **WHEN** the refused requester cannot read the collection
- **THEN** the refusal does not name the collection, and the audit entry has its ID and its name

#### Scenario: Collection that the namespace does not have
- **WHEN** a requester who cannot read the collections of the namespace submits a create from a blueprint whose collection was deleted or is in another namespace
- **THEN** the server refuses the submit with the answer that a requester who cannot read a collection gets, and only the audit entry tells that the namespace does not have the collection

#### Scenario: Reader of the collections and a collection that is gone
- **WHEN** a requester who can read each collection of the namespace submits a create from a blueprint whose collection was deleted
- **THEN** the server refuses the submit with the failure code `collection`, and the message says that the namespace does not have the collection

#### Scenario: Blueprint without a collection
- **WHEN** a requester submits a create from a blueprint that names no collection
- **THEN** the server refuses the submit with the failure code `collection`

#### Scenario: Grant that ends before the start
- **WHEN** the requester loses one of the two grants between the submit and the start of the revision
- **THEN** the server makes no unit, and the revision fails with a reason that names the missing action

### Requirement: Refuse bad input

If a request holds an input that the blueprint does not allow, then the server SHALL refuse it. The error SHALL name the input.

#### Scenario: Unknown input
- **WHEN** a request holds an unknown input
- **THEN** the server answers 422 with a failure that names the input, and makes no unit

### Requirement: Refuse a rule that the server cannot check

If the blueprint version has a rule that the server cannot check, then the server SHALL refuse the submit, name the rule and store nothing. These rules are a validation rule of an input, a policy rule, a quota rule with an expression, and a choice from the outputs of other units.

#### Scenario: Validation rule
- **WHEN** a request pins a blueprint version whose input has a validation rule
- **THEN** the server refuses the submit with a failure of the code `rule-unsupported` that names the input, and makes no request and no unit

#### Scenario: Policy rule
- **WHEN** a request pins a blueprint version with a policy rule
- **THEN** the server refuses the submit with a failure of the code `rule-unsupported`, and evaluates no rule

### Requirement: Keep a retired version

If a submit pins a retired blueprint version that is not the version of the last applied revision, then the server SHALL refuse it. The server SHALL accept a destroy.

#### Scenario: New request of a retired version
- **WHEN** a first submit pins a retired version
- **THEN** the server refuses it with a failure of the code `retired`

#### Scenario: Update of a request that pins the retired version
- **WHEN** a submit pins the retired version that its applied revision has
- **THEN** the server accepts it

### Requirement: Keep the tool of the unit

If a submit pins a blueprint version for another tool than the one of the unit, then the server SHALL refuse it.

#### Scenario: Version for another tool
- **WHEN** an update of an OpenTofu workspace pins a version for the Pulumi CLI
- **THEN** the server refuses it with a failure of the code `tool`

### Requirement: Refuse a submit during a freeze

If a change freeze of the namespace is active and the submit has no break-glass, then the server SHALL refuse it. If a submit has a break-glass and no freeze is active, then the server SHALL refuse it.

#### Scenario: Active freeze
- **WHEN** a person submits a request during a freeze with no break-glass
- **THEN** the server refuses the submit and stores nothing

#### Scenario: Break-glass
- **WHEN** a person who has `namespace:break-freeze` submits a request with a break-glass during a freeze
- **THEN** the revision names the freeze, and the audit entry has the kind `override` and the reason

### Requirement: Read only what the caller can read

If a caller has no action for a request, then the server SHALL answer a read as for a missing request and a submit with one denial text. The answer SHALL NOT tell whether the request exists.

#### Scenario: Read with no action
- **WHEN** a caller with no `self-service:read` on the unit of a request reads the request by its ID
- **THEN** the server answers with the text of a missing request, and writes the denial to the audit log

#### Scenario: Read before the unit exists
- **WHEN** a caller reads a request that has no unit yet
- **THEN** the server needs `self-service:request` on the blueprint, and answers with the text of a missing request without it

#### Scenario: List with no action
- **WHEN** a caller with no action lists the requests of a namespace
- **THEN** the server gives an empty list that says that it can lack requests, with and without requests in the namespace, and writes one entry to the audit log

#### Scenario: List with some requests that the caller cannot read
- **WHEN** a caller lists requests and can read only some of them
- **THEN** the server returns only these, says that the list can lack requests, and names no removed request

#### Scenario: Request of another namespace
- **WHEN** a caller reads the ID of a request through another namespace
- **THEN** the server answers not found

#### Scenario: Submit with no action
- **WHEN** a caller with no action submits a document
- **THEN** the denial has the same text for a request that exists, for one that does not, and for a namespace that does not exist

### Requirement: Refuse past quota

If a create exceeds a quota rule, then the server SHALL refuse the create and make no unit and no job.

#### Scenario: Units quota
- **WHEN** a create exceeds a units rule
- **THEN** the server answers 422 with a failure of the code `quota`, and makes no unit and no reservation

#### Scenario: Two windows of one scope
- **WHEN** a blueprint has two request limits for one scope, with two windows
- **THEN** one submit counts one time in each window

### Requirement: Other namespace

If a request names a blueprint of another namespace, then the server SHALL answer not found.

#### Scenario: Cross namespace
- **WHEN** a request names a blueprint of another namespace
- **THEN** the server answers 404 as for a missing name

### Requirement: Idempotent submit

When a client retries a submit with the same Idempotency-Key and body, the server SHALL return the same revision.

#### Scenario: Retry
- **WHEN** a client retries after a network failure
- **THEN** the server returns the same revision, unit and job

### Requirement: Settle or release the reservation

When a revision of a create ends, the server SHALL settle its reservation if a runner applied the unit or if the unit has state. Otherwise the server SHALL release it.

#### Scenario: Failed create
- **WHEN** the job of a create fails, and its unit has no state
- **THEN** the server releases the reservation, and the quota usage goes down by one

#### Scenario: Failed create with state
- **WHEN** a create fails or a restore ends it, and its unit has state
- **THEN** the server settles the reservation, and the unit still counts

### Requirement: End a restored revision

When a restore brings back a revision in flight, the server SHALL end it as failed with the reason `restored` and an audit entry. The failure and the audit entry SHALL say that the result is unknown and that a person must compare the infrastructure with the state before a new submit. The server SHALL NOT start its job again.

#### Scenario: Restore during an apply
- **WHEN** an operator restores a backup that holds a revision in flight
- **THEN** the revision is failed with the reason `restored`, one audit entry names it, and no job starts

#### Scenario: Submit after a restore
- **WHEN** a developer submits the next revision of that request
- **THEN** the server accepts it, and its start key is not the key of an earlier operation

### Requirement: Apply by the state write of the job

When the job of a revision writes the final state of the unit after a successful apply, the server SHALL mark the revision as applied in the transaction of the state write, with an audit entry that names the principal, the state version, the request and the revision. A state write of a person, of another job or with no job token SHALL NOT mark a revision. If the server cannot record who made the write, then the server SHALL still mark the revision and accept the state write. If the database or the append of the audit entry fails, then the state write SHALL fail.

#### Scenario: State write of a person
- **WHEN** a person writes the state of the unit while a revision is in flight
- **THEN** the state write succeeds, and the revision stays in flight

#### Scenario: State write of the job
- **WHEN** the job of the revision writes the final state after a successful apply
- **THEN** the revision is applied, and one audit entry names the write

#### Scenario: State write of another job
- **WHEN** another job writes the state of the unit, or a credential that is no job token names the job of the revision
- **THEN** the state write succeeds, and the revision stays in flight, also when the server cannot record the facts of the write

#### Scenario: Audit entry that fails
- **WHEN** the job of the revision writes the final state, and the append of the audit entry fails
- **THEN** the state write fails, and the revision stays in flight

#### Scenario: End of the job after its state write
- **WHEN** the state write applied the revision, and then the server handles the end of the job
- **THEN** the revision does not change, and the new audit entry has the same facts as the revision

#### Scenario: Second report with other facts
- **WHEN** a second report of the apply names another principal or another state version
- **THEN** the store refuses it, and the audit log gets no entry

### Requirement: Show how a request was applied

The server SHALL show how each applied revision was applied, in the API and in the audit entry of the apply: the state version, the principal and the access token that wrote it, the credential, the job, and the origin. The origin SHALL be `job`, `workload`, `unknown` or `not-recorded`. For `not-recorded`, the server SHALL show a cause from a fixed list, with no raw error and no text of the client. The server SHALL take the origin only from the credential that it checked, and never from a text of the client. The server SHALL NOT apply a revision with neither these facts nor a cause. The server SHALL show an ordinary subject with no change, and each other subject in an escaped form that shows the change.

#### Scenario: Applied by the runner job
- **WHEN** the job of the revision writes the final state with its job token
- **THEN** the revision and its audit entry show the state version, the principal, the job ID and the origin `job`

#### Scenario: Applied by a workload with a proven identity
- **WHEN** a token from a trust rule, for example the one of a CI pipeline, writes the state version that closes the write-back job
- **THEN** the revision and its audit entry show the state version, the principal, the token and the origin `workload`

#### Scenario: Applied with an access token
- **WHEN** an access token writes the state version that closes the write-back job, from a CI or from a workstation
- **THEN** the revision and its audit entry show the principal, the token and the origin `unknown`

#### Scenario: Applied by the bootstrap administrator
- **WHEN** the bootstrap administrator writes the state version that closes the write-back job
- **THEN** the revision and its audit entry show the kind `bootstrap-administrator` and the origin `unknown`

#### Scenario: Facts that the server cannot record
- **WHEN** the job of the revision writes the final state, and a fact of the write is missing, is in conflict with another fact or has a kind that the server does not know
- **THEN** the state write succeeds and the revision is applied. The revision and its audit entry show the origin `not-recorded`, the cause, and the state version and the job when each one is valid. They show nothing of the writer

#### Scenario: Subject with a line break
- **WHEN** the subject of the write has a line break, a direction override, a NUL or bytes that are not UTF-8
- **THEN** the state write succeeds, and the revision and its audit entry show the same escaped subject

#### Scenario: Commit in the state write
- **WHEN** a client reports a commit or the name of a CI with its state write
- **THEN** the origin does not change

#### Scenario: Job with no change
- **WHEN** the runner job of a revision succeeds and writes no state version, because its plan had no change
- **THEN** the revision shows the job ID, the origin `job` and that the job wrote no state version

#### Scenario: Job that wrote a state and says that it did not
- **WHEN** a change applies a revision with no state version, and the last final state of the unit is from the job of the revision
- **THEN** the store refuses it. The server then applies the revision with the origin `not-recorded`, the cause `facts-conflict` and the job

#### Scenario: Apply with no facts
- **WHEN** a change applies a revision and does not say how
- **THEN** the store refuses it, and the revision stays in flight

#### Scenario: Restore of an applied revision
- **WHEN** an operator restores a backup with an applied revision
- **THEN** the revision shows the same facts as before. The server refuses a backup whose applied revision has no facts

### Requirement: Read and list requests

The server SHALL list the requests of a namespace and read one request by its ID, for a caller who can read them. The requirement "Read only what the caller can read" gives the actions.

#### Scenario: Read a request
- **WHEN** a caller with `self-service:read` on the unit of a request reads the request by its ID
- **THEN** the server answers with the request, the state of its last revision and the job ID

### Requirement: Refuse a request without a runner pool

When a developer submits a Self-service request in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL make no unit, no job and no quota reservation.

#### Scenario: No runner pool refused
- **WHEN** a developer submits a valid Self-service request in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `self-service`, and makes no unit, no job and no quota reservation.

## ADDED Requirements

### Requirement: Request unit

When a developer submits a valid Self-service request, the server SHALL make one unit in its collection and start one job.

#### Scenario: Valid request applies
- **WHEN** a developer submits a valid request
- **THEN** the server makes the unit and starts one job that a runner applies

### Requirement: Refuse bad input

If a request holds an input that the blueprint does not allow, then the server SHALL refuse it. The error SHALL name the input.

#### Scenario: Unknown input
- **WHEN** a request holds an unknown input
- **THEN** the server answers 422 with a failure that names the input, and makes no unit

### Requirement: Refuse past quota

If a create exceeds a quota rule, then the server SHALL refuse the create and make no unit and no job.

#### Scenario: Units quota
- **WHEN** a create exceeds a units rule
- **THEN** the server answers 422 with a failure of the code `quota`, and makes no unit and no reservation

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

When a revision of a create ends, the server SHALL settle its reservation if a runner applied the unit. Otherwise the server SHALL release it.

#### Scenario: Failed create
- **WHEN** the job of a create fails
- **THEN** the server releases the reservation, and the quota usage goes down by one

### Requirement: Read and list requests

The server SHALL list the requests of a namespace and read one request by its ID, for a caller with `self-service:read`.

#### Scenario: Read a request
- **WHEN** a caller with `self-service:read` reads a request by its ID
- **THEN** the server answers with the request, the state of its last revision and the job ID

### Requirement: Refuse a request without a runner pool

When a developer submits a Self-service request in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL make no unit, no job and no quota reservation.

#### Scenario: No runner pool refused
- **WHEN** a developer submits a valid Self-service request in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `self-service`, and makes no unit, no job and no quota reservation.

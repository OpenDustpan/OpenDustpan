## ADDED Requirements

### Requirement: Start follows plan on final version

When the server records a final state version of a source unit, the server SHALL start a plan job with source kind trigger for each follows trigger whose source is that unit and whose when is applied.

#### Scenario: OpenTofu apply starts follower plan
- **WHEN** unit A writes a final state version and unit B has a follows trigger on A
- **THEN** the server starts one plan job with source kind trigger for unit B.

#### Scenario: Plan without final version starts nothing
- **WHEN** an OpenTofu plan writes no final state version
- **THEN** the server starts no follower plan.

### Requirement: One run per version

When the same final version event arrives again, the server SHALL start no new job.

#### Scenario: Duplicate event
- **WHEN** the same event arrives a second time
- **THEN** the server starts no new job.

### Requirement: Older version is refused

If an event names a version older than the last final version of the unit, then the server SHALL return ErrVersionMismatch.

#### Scenario: Older version
- **WHEN** an event names an older version
- **THEN** the server returns ErrVersionMismatch and starts nothing.

### Requirement: Refire after a missed event

When a caller fires a final state version through the trigger fire route, the server SHALL start one plan for each matching follows trigger that did not process that version.

#### Scenario: Refire of unfired version
- **WHEN** a caller fires a version that no follower processed
- **THEN** the server starts one plan for each matching follower.

### Requirement: Per-trigger errors

When the job service refuses the plan of one follower, the server SHALL record the error on that trigger.

#### Scenario: One refusal
- **WHEN** the job service refuses one follower
- **THEN** the server stores the error on that trigger and starts the other followers.

### Requirement: Read check of a trigger plan

While a plan that a person started through a trigger reads a source output, the server SHALL allow the read only when the current grants of the caller and of the last saver hold unit:read-outputs on the source. While a plan that a follows trigger started on its own reads a source output, the server SHALL use only the current grants of the run-as principal of the trigger. Until the server can prove the start of an automatic plan, it SHALL refuse each such read of another unit.

#### Scenario: Automatic plan
- **WHEN** the token of an automatic plan asks for a shared output of another unit, and the trigger, the run-as principal, its grants and the sharing rule all match
- **THEN** the server answers as for an unknown unit (404), returns no output and writes one denied audit entry.

#### Scenario: Missing saver
- **WHEN** a person started the plan and the last saver is missing, deleted or disabled
- **THEN** the server denies the read and writes an audit entry.

#### Scenario: Secret output
- **WHEN** the plan reads a secret output and the saver lacks unit:read-secrets
- **THEN** the server denies the read.

#### Scenario: Service job without a trigger
- **WHEN** a job that the namespace service started, for example a schedule or forge job, has no trigger reference and reads a shared output of another unit
- **THEN** the server denies the read as an unknown producer (404) and writes an audit entry that names the cause class.

#### Scenario: Cause of a refusal
- **WHEN** the server denies a read by a trigger job
- **THEN** the audit entry names one cause class: no valid trigger start, trigger gone, saver gone, run-as principal refused, grant missing, or a check that could not complete. It never names the saver, or a run-as principal that is not the starter of the job.

### Requirement: Version ID charset

When an upstream event carries a version ID, the server SHALL accept only the bytes a-z, A-Z, 0-9, dash, underscore and dot.

#### Scenario: Hostile version ID
- **WHEN** an event carries another byte
- **THEN** the server rejects the event and starts no plan.

### Requirement: Declared follower edge

When a follows trigger exists, the server SHALL expose a declared dependency edge from the source unit to the follower unit.

#### Scenario: Graph shows edge
- **WHEN** unit B has a follows trigger on A
- **THEN** the graph shows a declared edge and a normal delete of A is refused.

#### Scenario: Forced delete
- **WHEN** a caller forces the delete of A
- **THEN** the server deletes A.

### Requirement: Invalid row

If a stored follows trigger row fails validation, then the server SHALL start no plan for that row.

#### Scenario: Row fails validation
- **WHEN** a stored row no longer validates
- **THEN** the server starts no plan for it.

### Requirement: Refuse a hand fire without a runner pool

When a caller fires a final state version through the trigger fire route in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL start no job and mark no version as processed.

#### Scenario: No runner pool refused
- **WHEN** a caller fires a final state version in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `run-triggers`, and starts no job and marks no version as processed.

### Requirement: Follows start without a runner pool

When the server records a final state version of a source unit and the namespace of a follower has no runner pool with the purpose `jobs`, the server SHALL start no plan for that follower and SHALL write an audit entry with the code `runner.pool-required`.

#### Scenario: No runner pool when due
- **WHEN** the last runner pool for jobs of the namespace of a follower was deleted and its source records a final state version
- **THEN** the server starts no job, writes an audit entry with the code `runner.pool-required`, and names the follows trigger and the version in the audit entry.

## ADDED Requirements

### Requirement: Plan-only start

When an enabled trigger fires, the server SHALL start a plan job through the job service.

#### Scenario: Manual fire
- **WHEN** a principal with the plan-start grant fires an enabled trigger
- **THEN** the server starts a plan job and starts no apply job

#### Scenario: Disabled trigger
- **WHEN** a principal fires a disabled trigger
- **THEN** the server refuses the start and starts no job

### Requirement: Refuse follows cycle at save

When a saved follows trigger closes a loop, the server SHALL refuse the save with the ordered unit path.

#### Scenario: Direct cycle
- **WHEN** a principal saves a follows trigger that closes a loop
- **THEN** the server refuses with 409 and names the units of the loop in order

### Requirement: Enforce trigger limits

When a trigger save exceeds the per-unit or per-source limit, the server SHALL refuse the save.

#### Scenario: Unit limit
- **WHEN** a principal saves a twenty-first trigger on one unit
- **THEN** the server refuses with 422 and names the per-unit limit

### Requirement: Manage unit triggers

When a principal without the manage action on the unit saves a trigger, the server SHALL refuse the save.

#### Scenario: Create without grant
- **WHEN** a principal without the manage action creates a trigger
- **THEN** the server refuses with 403 and writes a denial audit entry

### Requirement: Refuse a trigger without a runner pool

When a principal saves a trigger that is on, enables or fires a trigger of a unit in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL store no trigger change and start no job. A save that leaves the trigger off SHALL need no runner pool.

#### Scenario: No runner pool refused
- **WHEN** a principal saves a trigger that is on, or fires a trigger, in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `run-triggers`, and stores no trigger change and starts no job.

### Requirement: Trigger start without a runner pool

When an enabled trigger fires without a person and the namespace has no runner pool with the purpose `jobs`, the server SHALL keep the trigger as it is and SHALL write an audit entry with the code `runner.pool-required`.

#### Scenario: No runner pool when due
- **WHEN** the last runner pool for jobs of the namespace was deleted and an enabled trigger fires without a person
- **THEN** the server starts no job, writes an audit entry with the code `runner.pool-required`, and names the trigger in the audit entry.

## ADDED Requirements

### Requirement: Counts of the stored plan

When the server evaluates the gates of `change.planned` for a job, the server SHALL give the gates the counts and the resource types of the stored plan that the next phase applies.

#### Scenario: Destroy plan
- **WHEN** the stored plan of a job deletes one resource
- **THEN** `context.plan.available` is `true` and `context.plan.destroy` is 1

#### Scenario: Plan with no changes
- **WHEN** the stored plan changes nothing
- **THEN** `context.plan.available` is `true` and each count is 0

#### Scenario: Import, move and forget
- **WHEN** the stored plan imports, moves or forgets a resource
- **THEN** the change counts in `context.plan.change`

#### Scenario: Only outputs or drift
- **WHEN** the stored plan changes only outputs, or only records a drift
- **THEN** `context.plan.available` is `true` and each count is 0

### Requirement: Unknown plan has no count

If the server cannot read the stored plan completely, then the server SHALL set `context.plan.available` to `false`, and SHALL add a warning to the decision.

#### Scenario: No readable part
- **WHEN** the runner stored only the part `plan-apply`
- **THEN** `context.plan.available` is `false`, each count is 0, and the decision warns that the facts of the plan are not available

#### Scenario: Unknown action
- **WHEN** the plan holds an action that the server does not know next to a delete
- **THEN** `context.plan.available` is `false`

#### Scenario: Storage with a short fault
- **WHEN** the plan storage gives an error and then answers
- **THEN** the gates get the counts of the plan

#### Scenario: Storage that does not answer
- **WHEN** the plan storage gives an error three times, or no answer in one minute
- **THEN** `context.plan.available` is `false`, and the record says that the plan storage did not answer

#### Scenario: Change with no type
- **WHEN** the plan holds a change with no resource type
- **THEN** `context.plan.available` is `false`

#### Scenario: Plan of another unit
- **WHEN** the change names a unit that is not the unit of the job
- **THEN** the server gives no count of the plan of the job

### Requirement: The unknown is visible

When a gate does not match, and other values of a group of facts that is not available could make it match, the server SHALL name the gate and the group in the record and in the answer of the job.

#### Scenario: Count gate and unknown plan
- **WHEN** a gate with the condition `context.plan.available && context.plan.destroy > 0` gets an unknown plan
- **THEN** the record and the answer of the job say that the gate did not check the plan

#### Scenario: Gate that another fact stops
- **WHEN** a gate reads an unknown plan, and its condition also needs a source that the change does not have
- **THEN** the record has no note at the gate

#### Scenario: Save of a gate that cannot match
- **WHEN** a person saves a `deny` gate whose condition cannot match while the plan is unknown
- **THEN** the server stores the gate, and the answer warns about it

#### Scenario: Caller who may not read the gates
- **WHEN** a caller without `namespace:read-gates` reads the job
- **THEN** the answer names no gate that did not check the plan

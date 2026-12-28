# job-destroy-result Specification

## Purpose
What the state of a stack or a workspace must hold at the end of a destroy job, so that the job ends `succeeded`, and who counts its resources.

## Requirements

### Requirement: A destroy job proves that its unit holds no resource
The server SHALL end a destroy job `succeeded` only when the step records support the success and the current state of the unit holds no managed resource.

#### Scenario: Nothing is left
- **WHEN** each step of the apply phase of a destroy job ended with the exit code 0, and the current state of the unit holds no managed resource
- **THEN** the job ends `succeeded`

#### Scenario: The unit never had a state
- **WHEN** a destroy job ends its steps with the exit code 0, and the unit has no state
- **THEN** the job ends `succeeded`

#### Scenario: Resources are left
- **WHEN** each step of the apply phase of a destroy job ended with the exit code 0, and the current state of the unit holds 3 managed resources
- **THEN** the job ends `failed` with the reason "the destroy left 3 resources in the state"

#### Scenario: The read of the state fails
- **WHEN** the server cannot read the state of the unit because the store does not answer
- **THEN** the server refuses the end of the phase with an error, and the job does not end `succeeded`

#### Scenario: Nobody can count the resources
- **WHEN** each step of the apply phase of a destroy job ended with the exit code 0, the client encrypted the state of the unit, and the runner reported no count
- **THEN** the job ends `failed` with the reason "the server cannot confirm the destroy: it cannot count the resources in the state"

#### Scenario: A create did not finish
- **WHEN** the steps of a destroy job of a stack succeeded, and the state holds no resource and records a create that did not finish
- **THEN** the job ends `failed` with the reason "the server cannot confirm the destroy: the state records a create that did not finish"

#### Scenario: The state is damaged
- **WHEN** the state of the unit does not parse, or its list of resources is not readable
- **THEN** the job ends `failed` with the same reason, also when the runner reported a count

#### Scenario: Another operation
- **WHEN** an apply job or a refresh job ends its last phase and the state holds resources
- **THEN** the job ends `succeeded`

### Requirement: The runner counts only when the server cannot read the state
For a state that the client encrypted, the server SHALL use the count that the runner reports with the end of the phase, and SHALL show in the job that the runner counted. The report SHALL name the state that the runner counted, and the server SHALL use the count only when this state is the current state of the unit. The server SHALL ignore this count when it can read the state.

#### Scenario: The runner reports no resource
- **WHEN** the client encrypted the state, and the runner reports 0 resources with the end of the destroy
- **THEN** the job ends `succeeded`, and the job document says that the runner counted

#### Scenario: The runner reports resources
- **WHEN** the client encrypted the state, and the runner reports 2 resources
- **THEN** the job ends `failed` with a reason that gives the number 2 and says that the runner counted

#### Scenario: The runner counted another state
- **WHEN** the client encrypted the state, and the runner reports 0 resources in a state that is not the current state of the unit, for example because the configuration uses a local state
- **THEN** the job ends `failed` with the reason "the server cannot confirm the destroy: the runner counted another state, not the current state"

#### Scenario: A process of the count does not end
- **WHEN** the launcher cannot end a process that the count started
- **THEN** the step fails, no next step starts, and the job does not end `succeeded`

#### Scenario: The server can read the state
- **WHEN** the runner reports 0 resources, and the server counts 1 in the state
- **THEN** the job ends `failed` with the reason "the destroy left 1 resource in the state"

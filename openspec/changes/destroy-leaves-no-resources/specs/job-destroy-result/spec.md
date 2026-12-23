## ADDED Requirements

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

#### Scenario: Another operation
- **WHEN** an apply job or a refresh job ends its last phase and the state holds resources
- **THEN** the job ends `succeeded`

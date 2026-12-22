## MODIFIED Requirements

### Requirement: Phase that finishes during a cancel

When the executor of a canceling job finishes its phase instead of giving back its claim, the server SHALL end the durable operation as canceled and move the job by the result of the phase, in one transaction. When the phase failed, the job SHALL end as canceled if no change began, and as failed if a change began.

The server SHALL decide whether a change began from its own step records only. A deliver phase, a step that changes resources, a step that the job does not have, and a phase other than a plan phase with no step record SHALL count as a change.

A job that ends as canceled after a person canceled it while it ran SHALL have a reason that names the person, the time and the reason that the person gave.

#### Scenario: Last phase succeeded
- **WHEN** the last phase of a canceling runner job finishes with success
- **THEN** the job state reads succeeded, and the durable operation reads canceled

#### Scenario: Earlier phase succeeded
- **WHEN** a phase of a canceling job finishes with success, and more phases follow
- **THEN** the job state and the durable operation both read canceled, and no further phase starts

#### Scenario: Phase failed
- **WHEN** a phase of a canceling job finishes with a failure, and no change began
- **THEN** the job state and the durable operation both read canceled, and the reason of the job names the person who canceled it

#### Scenario: Phase failed after a change began
- **WHEN** a phase of a canceling job finishes with a failure, and a step that changes resources began
- **THEN** the job state reads failed with the message of the executor, and the durable operation reads canceled

#### Scenario: Phase failed with no step record
- **WHEN** an apply phase of a canceling job finishes with a failure, and the server has no step record of the phase
- **THEN** the job state reads failed, and the durable operation reads canceled

#### Scenario: Deliver phase failed
- **WHEN** the deliver phase of a canceling job finishes with a failure
- **THEN** the job state reads failed, and the durable operation reads canceled

#### Scenario: Deliver phase succeeded
- **WHEN** the deliver phase of a canceling write-back job finishes with a recorded delivery
- **THEN** the job state reads awaiting-state, and the durable operation reads canceled

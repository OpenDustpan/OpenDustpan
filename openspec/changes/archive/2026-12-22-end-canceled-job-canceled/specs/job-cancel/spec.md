## MODIFIED Requirements

### Requirement: Cancel of a running job ends both records through the executor

When a developer cancels a running job, the server SHALL move the job to canceling and record the cancel request on the durable operation. When the executor then gives back its claim, the server SHALL end both in one transaction. The durable operation SHALL end as canceled. The job SHALL end as canceled, or as failed when a step that changes resources, a direct push or a step that the job does not have began. The commit of a review request is only on the branch of the job, so it SHALL NOT end the job as failed. When the open of the review request began, the job SHALL end as failed.

#### Scenario: Cancel of a running job
- **WHEN** a developer cancels a running job
- **THEN** the job state reads canceling, and the durable operation holds the cancel request and stays open

#### Scenario: Executor ends a canceling job
- **WHEN** the executor of a canceling job gives back its claim, and no step that changes resources began
- **THEN** the job state and the durable operation both read canceled

#### Scenario: Executor ends a canceling job after a change began
- **WHEN** the executor of a canceling job gives back its claim, and a step that changes resources began
- **THEN** the job state reads failed, and the durable operation reads canceled

#### Scenario: Executor ends a canceling job after a direct push began
- **WHEN** the executor of a canceling write-back job with a direct push gives back its claim, and the commit step began
- **THEN** the job state reads failed with a reason that names the trailer of the commit, and the durable operation reads canceled

#### Scenario: Executor ends a canceling job after the commit of a review request began
- **WHEN** the executor of a canceling write-back job with a review request gives back its claim, and the commit step began
- **THEN** the job state and the durable operation both read canceled, and the operation that abandons the delivery exists

### Requirement: Phase that finishes during a cancel

When the executor of a canceling job finishes its phase instead of giving back its claim, the server SHALL end the durable operation as canceled and move the job by the result of the phase, in one transaction. When the phase failed, the job SHALL end as canceled if no change began, and as failed if a change began.

When the last phase of a runner job succeeded, the job SHALL end as canceled if no change began, and as succeeded if a change began. A plan that the phase stored SHALL stay readable.

The server SHALL decide whether a change began from its own records only. A recorded delivery, a deliver phase, a step that changes resources, a step that the job does not have, and a phase other than a plan phase with no step record SHALL count as a change.

A job that ends as canceled after a person canceled it while it ran SHALL have a reason that names the person, the time and the reason that the person gave.

#### Scenario: Last phase succeeded after a change began
- **WHEN** the last phase of a canceling runner job finishes with success, and a step that changes resources began
- **THEN** the job state reads succeeded, and the durable operation reads canceled

#### Scenario: Plan completed during the cancel
- **WHEN** a plan job stores its plan and finishes its last phase with success after a developer canceled it
- **THEN** the job state and the durable operation both read canceled, and the plan stays readable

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
- **THEN** the job state reads awaiting-state with no reason, and the durable operation reads canceled

### Requirement: Claim that is lost during a cancel

If the claim of a canceling job expires before the executor ends it, then the next claim that takes the operation SHALL end the job and the operation in one transaction, and SHALL give no work to the runner. The durable operation SHALL end as canceled. The job SHALL end as canceled, or as failed when a step that changes resources, a direct push or a step that the job does not have began. The commit of a review request is only on the branch of the job, so it SHALL NOT end the job as failed. When the open of the review request began, the job SHALL end as failed. Until that claim, the job stays in canceling.

If the operation of a canceling job ended without the job, or does not exist after a restore, then the reconcile schedule SHALL end the job by the same rule.

#### Scenario: Claim expires and no change began
- **WHEN** the claim of a canceling job expires, no step that changes resources began, and a runner of the pool polls
- **THEN** the job state and the durable operation both read canceled, and the unit is free for the next job

#### Scenario: Claim expires after a change began
- **WHEN** the claim of a canceling job expires, a step that changes resources began, and a runner of the pool polls
- **THEN** the job state reads failed, and the durable operation reads canceled

#### Scenario: Operation ended without the job
- **WHEN** the operation of a canceling job ended, no step that changes resources began, and the reconcile schedule runs
- **THEN** the job state reads canceled

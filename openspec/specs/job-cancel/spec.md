# job-cancel Specification

## Purpose

A cancel ends a job and the durable operation of its current phase. This spec gives the end of both records for each state of the job, the states that refuse a cancel, and what a failed write leaves. It stops at these two records: the access checks of the route are in `job-actions`. It does not cover how a runner stops a tool process, the work of the operation that abandons a delivery, or the cancel of a Pulumi update.

## Requirements

### Requirement: Cancel of a job with no live claim

When a developer cancels a dispatched job whose durable operation no runner claimed, the server SHALL end the job and that operation as canceled in one transaction.

When a developer cancels a job in the state queued or awaiting-approval, the server SHALL end the job as canceled and SHALL NOT start an operation for it. Such a job has no open durable operation for its current phase. After an earlier phase, for example the plan phase of an apply job, the server SHALL leave the operation of that phase as it ended.

#### Scenario: Cancel of a dispatched job
- **WHEN** a developer cancels a dispatched job that no runner claimed
- **THEN** the job state and the durable operation both read canceled

#### Scenario: Cancel of a queued job before its first phase
- **WHEN** a developer cancels a queued job that never dispatched
- **THEN** the job state reads canceled, and the job has no runner operation

#### Scenario: Cancel of a queued job after its plan phase
- **WHEN** a developer cancels an apply job that went back to queued after its plan phase
- **THEN** the job state reads canceled, the operation of the plan phase still reads succeeded, and the apply phase has no operation

#### Scenario: Cancel in awaiting-approval
- **WHEN** a developer cancels an apply job that waits for approval after its plan phase
- **THEN** the job state reads canceled at once, the operation of the plan phase still reads succeeded, and the apply phase has no operation

### Requirement: Cancel between the claim and the start of a phase

A runner claims the durable operation before the job moves to running. When a developer cancels a dispatched job whose operation a runner already claimed, the server SHALL end the job as canceled at once and record a cancel request on the operation. The operation SHALL end as canceled when the server refuses the claim for the job, or when a later claim takes the operation after the first claim expired.

#### Scenario: Cancel after the claim of the operation
- **WHEN** a runner claimed the operation of a dispatched job, and a developer cancels the job before it moves to running
- **THEN** the job state reads canceled, and the operation stays open with the cancel request

#### Scenario: Claim of the canceled job expires
- **WHEN** the claim of that operation expires and a runner of the pool polls
- **THEN** the durable operation reads canceled, and the runner gets no work from it

### Requirement: Cancel of a job that awaits a state

When a developer cancels a job in the state awaiting-state whose review request is not merged, the server SHALL end the job as canceled and start the operation that abandons its delivery, in one transaction.

#### Scenario: Cancel with an open review request
- **WHEN** a developer cancels a job that waits for the state of its review request, and the review request is not merged
- **THEN** the job state reads canceled, and the operation that abandons the delivery exists

### Requirement: Refusal after a delivery that is in git for good

If the job recorded a direct push or a merged review request, then the server SHALL refuse the cancel with 409 job.wrong-state and SHALL leave the job unchanged. The job then waits for its state version.

#### Scenario: Cancel after a direct push
- **WHEN** a developer cancels a job in awaiting-state that delivered with a direct push
- **THEN** the server answers 409 job.wrong-state, and the job stays in awaiting-state

#### Scenario: Cancel after the merge of the review request
- **WHEN** a developer cancels a job in awaiting-state whose review request is merged
- **THEN** the server answers 409 job.wrong-state, and the job stays in awaiting-state

### Requirement: Cancel of a running job ends both records through the executor

When a developer cancels a running job, the server SHALL move the job to canceling and record the cancel request on the durable operation. When the executor then gives back its claim, the server SHALL end both in one transaction. The durable operation SHALL end as canceled. When the deliver phase recorded its delivery, the job SHALL move to awaiting-state. Else the job SHALL end as canceled, or as failed when a step that changes resources, a direct push or a step that the job does not have began. The commit of a review request is only on the branch of the job, so it SHALL NOT end the job as failed. When the open of the review request began, the job SHALL end as failed.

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
- **THEN** the job state reads failed with a reason that says that the result is not known and names the trailer of the commit, and the durable operation reads canceled

#### Scenario: Executor ends a canceling job after the open of a review request began
- **WHEN** the executor of a canceling write-back job gives back its claim, the open of the review request began, and the job has no record of a delivery
- **THEN** the job state reads failed with a reason that says that the result is not known and names the branch of the review request

#### Scenario: Executor ends a canceling job after the record of a delivery
- **WHEN** the deliver phase of a canceling write-back job recorded its delivery, and the executor then gives back its claim, loses it or reports a failure
- **THEN** the job state reads awaiting-state with the delivery and no reason, and the durable operation reads canceled

#### Scenario: Executor ends a canceling job after the commit of a review request began
- **WHEN** the executor of a canceling write-back job with a review request gives back its claim, and the commit step began
- **THEN** the job state and the durable operation both read canceled, and the operation that abandons the delivery exists

### Requirement: Phase that finishes during a cancel

When the executor of a canceling job finishes its phase instead of giving back its claim, the server SHALL end the durable operation as canceled and move the job by the result of the phase, in one transaction. When the phase failed, the job SHALL end as canceled if no change began, and as failed if a change began. When the deliver phase recorded its delivery, the job SHALL move to awaiting-state also when the phase failed.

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
- **WHEN** the deliver phase of a canceling job finishes with a failure and no record of a delivery
- **THEN** the job state reads failed, with the message of the executor and, when a direct push or the open of a review request began, the reason for an unknown result, and the durable operation reads canceled

#### Scenario: Deliver phase succeeded
- **WHEN** the deliver phase of a canceling write-back job finishes with a recorded delivery
- **THEN** the job state reads awaiting-state with no reason, and the durable operation reads canceled

### Requirement: Claim that is lost during a cancel

If the claim of a canceling job expires before the executor ends it, then the next claim that takes the operation SHALL end the job and the operation in one transaction, and SHALL give no work to the runner. The durable operation SHALL end as canceled. When the deliver phase recorded its delivery, the job SHALL move to awaiting-state. Else the job SHALL end as canceled, or as failed when a step that changes resources, a direct push or a step that the job does not have began. The commit of a review request is only on the branch of the job, so it SHALL NOT end the job as failed. When the open of the review request began, the job SHALL end as failed. Until that claim, the job stays in canceling.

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

### Requirement: Cancel of a damaged job

When a developer cancels a job whose stored body the server cannot read, the server SHALL set the job state to failed, SHALL answer with a reason that says that it cannot tell if a change began, and SHALL leave the durable operation of the job unchanged. The audit entry SHALL name the person and the new state.

#### Scenario: Cancel of a damaged dispatched job
- **WHEN** a developer cancels a damaged job whose durable operation is pending
- **THEN** the job state reads failed, and the operation is still pending with no cancel request

#### Scenario: Second cancel of a damaged job
- **WHEN** a developer cancels a damaged job that a cancel already ended
- **THEN** the server answers 409 job.wrong-state, and the job state still reads failed

### Requirement: Failed cancel keeps both

If a write fails during a cancel or during the end by the executor, then the server SHALL leave the job and its durable operations unchanged, and SHALL start no operation.

#### Scenario: Job write fails
- **WHEN** a job is queued, awaiting-approval, dispatched, running, canceling or awaiting-state, and the write of the job row fails
- **THEN** the job, its operation and the audit log are unchanged, the request returns an error, and the same request succeeds after the database accepts writes again

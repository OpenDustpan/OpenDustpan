# job-cancel Specification

## Purpose

A cancel ends a job and the durable operation behind it together. This spec gives the end of both for each state of the job, and what a failed write leaves.

## Requirements

### Requirement: Cancel of a job with no live claim

When a developer cancels a dispatched job that no runner claimed, the server SHALL end the job and its durable operation as canceled in one transaction. A queued job has no durable operation. When a developer cancels a queued job, the server SHALL end the job as canceled and SHALL NOT start an operation for it.

#### Scenario: Cancel of a dispatched job
- **WHEN** a developer cancels a dispatched job that no runner claimed
- **THEN** the job state and the durable operation both read canceled

#### Scenario: Cancel of a queued job
- **WHEN** a developer cancels a queued job
- **THEN** the job state reads canceled, and the job has no runner operation

### Requirement: Cancel of a job that awaits a state

When a developer cancels a job in the state awaiting-state, the server SHALL end the job as canceled and start the operation that abandons its delivery, in one transaction.

#### Scenario: Cancel in awaiting-state
- **WHEN** a developer cancels a job that waits for the state of its review request
- **THEN** the job state reads canceled, and the operation that abandons the delivery exists

### Requirement: Cancel of a running job ends both records through the executor

When a developer cancels a running job, the server SHALL move the job to canceling and record the cancel request on the durable operation. When the executor then gives back its claim, the server SHALL end both in one transaction. The durable operation SHALL end as canceled. The job SHALL end as canceled, or as failed when a step that changes resources began.

#### Scenario: Cancel of a running job
- **WHEN** a developer cancels a running job
- **THEN** the job state reads canceling, and the durable operation holds the cancel request and stays open

#### Scenario: Executor ends a canceling job
- **WHEN** the executor of a canceling job gives back its claim, and no step that changes resources began
- **THEN** the job state and the durable operation both read canceled

#### Scenario: Executor ends a canceling job after a change began
- **WHEN** the executor of a canceling job gives back its claim, and a step that changes resources began
- **THEN** the job state reads failed, and the durable operation reads canceled

### Requirement: Failed cancel keeps both

If a write fails during a cancel or during the end by the executor, then the server SHALL leave the job and its durable operation unchanged.

#### Scenario: Job write fails
- **WHEN** the write of the job row fails after the write of the durable operation
- **THEN** both are unchanged, the request returns an error, and the same request succeeds after the database accepts writes again

## MODIFIED Requirements

### Requirement: Cancel of a running job ends both records through the executor

When a developer cancels a running job, the server SHALL move the job to canceling and record the cancel request on the durable operation. When the executor then gives back its claim, the server SHALL end both in one transaction. The durable operation SHALL end as canceled. When the deliver phase recorded its delivery, the job SHALL move to awaiting-state. Else the job SHALL end as canceled, or as failed when a step that changes resources, a direct push or a step that the job does not have began. A direct push SHALL NOT count when the job has the record that it made no commit. The commit of a review request is only on the branch of the job, so it SHALL NOT end the job as failed. When the open of the review request began, the job SHALL end as failed.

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
- **WHEN** the executor of a canceling write-back job with a direct push gives back its claim, the commit step began, and the executor recorded no result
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

When the executor of a canceling job finishes its phase instead of giving back its claim, the server SHALL end the durable operation as canceled and move the job by the result of the phase, in one transaction. When the phase failed, the job SHALL end as canceled if no change began, and as failed if a change began. A direct push that has the record that it made no commit SHALL NOT count as a change. When the deliver phase recorded its delivery, the job SHALL move to awaiting-state also when the phase failed.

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

## ADDED Requirements

### Requirement: Record of a direct push that made no commit

When the write-back executor knows that its direct push made no commit, the server SHALL store the cause, the claim and the time in the transaction that ends the claim. A canceling job SHALL then end as canceled. Each other job SHALL end as failed with the message of the executor.

The server SHALL refuse the record, and change nothing, when the claim is not live, when the fence is stale, when another claim began the push too, when the commit step ended, and when the job has a delivery. No runner SHALL be able to write the record.

The executor SHALL write the record only when it is the first claim that began the push, when the Git host refused each call that it made for the commit, when a search of the branch after the last call ended and found no commit of the job, and when it could still read the branch after that search.

#### Scenario: The Git host refuses the push of a canceled job
- **WHEN** a person cancels a job during its direct push, the Git host refuses the commit, and the search of the branch finds no commit of the job
- **THEN** the job state and the durable operation both read canceled, and the job has the record with the cause refused

#### Scenario: The cancel arrives before the call
- **WHEN** the executor recorded the begin of the push, and the cancel arrives before it calls the Git host
- **THEN** the job state reads canceled, and the job has the record with the cause not-sent

#### Scenario: The Git host gives no answer
- **WHEN** a call for the commit gets no clear answer, and the search of the branch finds no commit
- **THEN** a canceled job reads failed, and the job has no such record

#### Scenario: The search fails
- **WHEN** the Git host refuses the commit, and the search of the branch fails or ends early
- **THEN** a canceled job reads failed, and the job has no such record

#### Scenario: The connection loses its access
- **WHEN** the Git host refuses the commit, and the connection can no longer read the branch
- **THEN** a canceled job reads failed, and the job has no such record

#### Scenario: Another claim began the push
- **WHEN** the server stopped during the push, and a later claim says that no commit was made
- **THEN** the server refuses the record and changes nothing

### Requirement: Result of a direct push in the API

When a job ended, its direct push began and it has no delivery, the job in the API SHALL have the field `push`. Its `result` SHALL be `not-made` when the job has the record of no commit, with the cause and the time, and `not-known` otherwise. The `reason` SHALL tell why. For `not-known`, it SHALL name the trailer to search for.

#### Scenario: A push that made no commit
- **WHEN** a developer reads a job whose direct push has the record of no commit
- **THEN** `push.result` is `not-made`, and `push.cause` is `not-sent` or `refused`

#### Scenario: A push with an unknown result
- **WHEN** a developer reads a failed job whose direct push began, with no delivery and no record of no commit
- **THEN** `push.result` is `not-known`, and `push.reason` names the trailer of the commit

## ADDED Requirements

### Requirement: Helper failure

The system SHALL stop the workload within the agreed bound and refuse success even if the Job reports Complete.

#### Scenario: Helper failure

- **WHEN** the helper disappears during a command
- **THEN** the system must stop the workload within the agreed bound, refuse success even if the Job reports Complete and write an audit entry with the outcome denied

### Requirement: Workload failure

The system SHALL report a failed operation with the tool exit status.

#### Scenario: Workload failure

- **WHEN** the workload exits 43 and the helper exits zero
- **THEN** the system must report a failed operation with the tool exit status

#### Scenario: Success without evidence

- **WHEN** the helper reports success and the signed result is missing, or the termination evidence disagrees with the result
- **THEN** the system must refuse success and write an audit entry with the outcome denied

### Requirement: Duplicate pod

The system SHALL bind only one pod and refuse the second start.

#### Scenario: Duplicate pod

- **WHEN** two pods request the same invocation
- **THEN** the system must bind only one pod, refuse the second start and write an audit entry with the outcome denied

### Requirement: Authenticated result

The system SHALL accept a result only when it is authenticated for the bound claim and pod UID, and only once.

#### Scenario: Forged or replayed result

- **WHEN** the workload sends a forged result, or sends a result again after the server accepted one
- **THEN** the system must refuse the message and write an audit entry with the outcome denied

#### Scenario: Result for another claim or pod

- **WHEN** a result names another claim or another pod UID
- **THEN** the system must refuse the message, make no completion record and write an audit entry with the outcome denied

### Requirement: Cancellation

The system SHALL interrupt the workload, wait for the grace of the pool and verify termination before releasing its environment.

#### Scenario: Cancellation

- **WHEN** a user cancels a running operation
- **THEN** the system must interrupt the workload, wait for the grace of the pool, delete only the Job with the recorded UID and verify termination before releasing its environment

#### Scenario: Requests of a canceled job

- **WHEN** a user cancels a running operation, and the operation asks for a new step, a new credential, a new lock, a read or another unit
- **THEN** the system must refuse the request at once and write an audit entry with the outcome denied

#### Scenario: Last state write of a canceled job

- **WHEN** a canceled operation that passed the apply decision writes state under the lock that it already holds, or releases this lock, before its process ends and before the grace passes
- **THEN** the system must accept the request

#### Scenario: Canceled plan

- **WHEN** a canceled operation that did not pass the apply decision writes state under its lock
- **THEN** the system must refuse the write with 403, write an audit entry with the outcome denied, and still accept the release of the lock

#### Scenario: Write after the grace

- **WHEN** a canceled operation sends a request after the grace
- **THEN** the system must refuse the request and keep the current state

#### Scenario: Cancellation refused

- **WHEN** a caller without `job:cancel` cancels a running operation
- **THEN** the system must refuse the cancel with 403, keep the operation running and write an audit entry with the outcome denied

### Requirement: Uncertain termination

The system SHALL report an unknown outcome, keep the state lock and prevent replay even after takeover.

#### Scenario: Uncertain termination

- **WHEN** no signed result arrives before the stored deadline of a changing command that has a recorded start, also when the pod is gone
- **THEN** the system must report an unknown outcome with its reason, keep the state lock, prevent replay even after takeover and write an audit entry with the outcome denied for the refused replay

#### Scenario: Cleanup fails after the result

- **WHEN** the cleanup fails after the signed result arrived
- **THEN** the system must keep the recorded outcome and record the failure

#### Scenario: Logs fail after the result

- **WHEN** the signed result arrived and the logs did not close
- **THEN** the system must keep the recorded outcome and show that the logs are incomplete

#### Scenario: No evidence after the result

- **WHEN** the signed result arrived and no evidence of termination arrives
- **THEN** the system must keep the recorded outcome, show that the evidence is missing and not release the environment

#### Scenario: Release without the action

- **WHEN** a caller without `unit:write-forced` releases the lock of an unknown outcome
- **THEN** the system must refuse the release, name the missing action and write an audit entry with the outcome denied

#### Scenario: Result after the lease

- **WHEN** the lease expired and the signed result of an apply or a destroy, of the claim that started the step, arrives before the stored deadline
- **THEN** the system must accept the result only if no other runner took the claim and no person released the lock, and must refuse each other result with an audit entry with the outcome denied

#### Scenario: Lock after a late result

- **WHEN** the system accepts a result of an apply or a destroy after the lease of the claim expired
- **THEN** the job must end with the outcome that the result reports, the state lock must stay held until a person with `unit:write-forced` releases it with an audited force-unlock, the system must send the alert and show both banners, and the job must show the time of the result, each refused state write and the field that says if the state lock is still held

#### Scenario: Result after the force-unlock

- **WHEN** a signed result arrives after a person released the lock
- **THEN** the system must change nothing and write one audit entry on the job, with the outcome denied and the outcome that the result reported

#### Scenario: Job document of an unknown outcome

- **WHEN** a person reads a job with an unknown outcome
- **THEN** the document must have the state `failed`, the outcome in its own field, and a field that says if the state lock is still held

#### Scenario: Canceled job

- **WHEN** a person reads a job that a person canceled while it ran
- **THEN** the document must name who canceled the job and give the reason of the cancel

#### Scenario: Code in the job document

- **WHEN** the server gives a code for the end of a job
- **THEN** the document must have the code in its own field, and must not put the code in `reason`

#### Scenario: Job that a restore rolled back

- **WHEN** a person reads a job that a restore rolled back
- **THEN** the document must have the mark of the restore, also when the operation of the job still exists

#### Scenario: Plan on a lost node

- **WHEN** a node disappears during a plan
- **THEN** the system must end the claim, then release its lock, and then allow a new run

### Requirement: Grace of the pool

The system SHALL accept a cancel grace from 30 seconds to 30 minutes, with both limits included, and show the effective value.

#### Scenario: Grace outside the range

- **WHEN** a person sets a cancel grace below 30 seconds or above 30 minutes
- **THEN** the system must refuse the value and write an audit entry with the outcome denied

### Requirement: Wait for the end

The system SHALL store the deadline of the wait on the job, 15 minutes after the lease of the claim expires.

#### Scenario: Deadline of the wait

- **WHEN** the server restarts or another runner takes the claim during the wait
- **THEN** the system must keep the stored deadline

#### Scenario: Late message

- **WHEN** a log or a state write arrives after the lease of the claim expired, or a result arrives after the stored deadline
- **THEN** the system must refuse it, change nothing and write an audit entry with the outcome denied

### Requirement: Revocation at the end

The system SHALL revoke the job token and the step credentials on evidence that the pod ended, and never because of an error of the contact with the cluster.

#### Scenario: Pod ended

- **WHEN** the Kubernetes API confirms that each container terminated or that the pod with the recorded UID does not exist
- **THEN** the system must revoke the job token and the step credentials at once

#### Scenario: Transient cluster error

- **WHEN** a read of the cluster fails while the pod runs
- **THEN** the system must keep the outcome open and revoke nothing

### Requirement: Failure before the start

The system SHALL release the state lock and allow a new run when the infrastructure fails before the recorded start.

#### Scenario: Failure before the start

- **WHEN** the infrastructure fails before the recorded start of an apply or a destroy
- **THEN** the system must fail the job, release the state lock and allow a new run

### Requirement: Job of the claim

The system SHALL act only on the Job with the recorded UID.

#### Scenario: Foreign Job

- **WHEN** another principal made a Job under the name of the claim
- **THEN** the system must refuse that Job, not delete it and write an audit entry with the outcome denied

### Requirement: Alert of an unknown outcome

The system SHALL send a separate event with a high severity and show a banner on the unit page and on the job page.

#### Scenario: Alert

- **WHEN** a job gets the outcome unknown
- **THEN** the system must send the event through the notification sinks and show both banners until an audited force-unlock

### Requirement: Limits of the helper

The system SHALL limit the reads of the helper, the rate of refused connections and the size of the checkout volume.

#### Scenario: Helper limits

- **WHEN** a workload exceeds a limit of the helper
- **THEN** the system must refuse the request and write a limited number of audit entries with the outcome denied

#### Scenario: Refusal outside a session

- **WHEN** the coordinator refuses a pod before a session opens or after it ends
- **THEN** the system must write the audit entry with the outcome denied at the release of the claim, or at the expiry of its lease

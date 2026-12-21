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

- **WHEN** the helper reports success and the result, the log closure or the termination evidence is missing or disagrees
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

#### Scenario: Cancellation refused

- **WHEN** a caller without `job:cancel` cancels a running operation
- **THEN** the system must refuse the cancel with 403, keep the operation running and write an audit entry with the outcome denied

### Requirement: Uncertain termination

The system SHALL report an unknown outcome, keep the state lock and prevent replay even after takeover.

#### Scenario: Uncertain termination

- **WHEN** no signed result arrives after the recorded start of a changing command, also when the pod is gone
- **THEN** the system must report an unknown outcome with its reason, keep the state lock, prevent replay even after takeover and write an audit entry with the outcome denied for the refused replay

#### Scenario: Cleanup fails after the result

- **WHEN** the cleanup or the logs fail after the signed result arrived
- **THEN** the system must keep the recorded outcome and record the failure

#### Scenario: Plan on a lost node

- **WHEN** a node disappears during a plan
- **THEN** the system must end the claim, then release its lock, and then allow a new run

### Requirement: Grace of the pool

The system SHALL accept a cancel grace from 30 seconds to 30 minutes, with both limits included, and show the effective value.

#### Scenario: Grace outside the range

- **WHEN** a person sets a cancel grace below 30 seconds or above 30 minutes
- **THEN** the system must refuse the value and write an audit entry with the outcome denied

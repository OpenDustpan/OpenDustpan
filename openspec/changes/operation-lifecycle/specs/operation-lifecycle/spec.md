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

The system SHALL revoke grants, interrupt the workload and verify termination before releasing its environment.

#### Scenario: Cancellation

- **WHEN** a user cancels a running operation
- **THEN** the system must revoke grants, interrupt the workload and verify termination before releasing its environment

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

The system SHALL report uncertainty and prevent replay even after takeover.

#### Scenario: Uncertain termination

- **WHEN** a node disappears after the recorded start of a changing command
- **THEN** the system must report uncertainty, prevent replay even after takeover and write an audit entry with the outcome denied for the refused replay

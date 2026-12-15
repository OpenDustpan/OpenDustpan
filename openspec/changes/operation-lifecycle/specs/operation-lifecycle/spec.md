## ADDED Requirements

### Requirement: Helper failure

The system SHALL stop the workload within the agreed bound and refuse success even if the Job reports Complete.

#### Scenario: Helper failure

- **WHEN** the helper disappears during a command
- **THEN** the system must stop the workload within the agreed bound and refuse success even if the Job reports Complete

### Requirement: Workload failure

The system SHALL report a failed operation with the tool exit status.

#### Scenario: Workload failure

- **WHEN** the workload exits 43 and the helper exits zero
- **THEN** the system must report a failed operation with the tool exit status

### Requirement: Duplicate pod

The system SHALL bind only one pod and refuse the second start.

#### Scenario: Duplicate pod

- **WHEN** two pods request the same invocation
- **THEN** the system must bind only one pod and refuse the second start

### Requirement: Cancellation

The system SHALL revoke grants, interrupt the workload and verify termination before releasing its environment.

#### Scenario: Cancellation

- **WHEN** a user cancels a running operation
- **THEN** the system must revoke grants, interrupt the workload and verify termination before releasing its environment

### Requirement: Uncertain termination

The system SHALL report uncertainty and prevent replay even after takeover.

#### Scenario: Uncertain termination

- **WHEN** a node disappears after the recorded start of a changing command
- **THEN** the system must report uncertainty and prevent replay even after takeover

## ADDED Requirements

### Requirement: Restricted admission

The system SHALL run both containers as distinct non-root users with no added capabilities or persistent claim.

#### Scenario: Restricted admission

- **WHEN** a pool starts a standard project
- **THEN** the system must run both containers as distinct non-root users with no added capabilities or persistent claim

### Requirement: Workspace continuity

The system SHALL expose it to the tool and discard the workspace before the next operation.

#### Scenario: Workspace continuity

- **WHEN** preparation generates a file
- **THEN** the system must expose it to the tool and discard the workspace before the next operation

### Requirement: Private controls

The system SHALL keep the helper session, private files and coordinator permissions outside the workload.

#### Scenario: Private controls

- **WHEN** the workload starts
- **THEN** the system must keep the helper session, private files and coordinator permissions outside the workload

### Requirement: Pool limits

The system SHALL withhold handoff and report the mismatch.

#### Scenario: Pool limits

- **WHEN** admission changes the selected service account
- **THEN** the system must withhold handoff and report the mismatch

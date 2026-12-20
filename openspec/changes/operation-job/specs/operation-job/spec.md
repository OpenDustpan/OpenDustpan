## ADDED Requirements

### Requirement: Restricted admission

The system SHALL run both containers as distinct non-root users with no added capabilities or persistent claim.

#### Scenario: Restricted admission

- **WHEN** a pool starts a standard project
- **THEN** the system must run both containers as distinct non-root users with no added capabilities or persistent claim

#### Scenario: Template with a shared or host namespace

- **WHEN** the pod template sets `shareProcessNamespace`, `hostNetwork`, `hostPID`, `hostIPC`, a `hostPath` volume, a privileged container, an added capability, an image with no digest, an ephemeral container, a field or a volume that the design does not name
- **THEN** the coordinator must refuse the template before the create and write an audit entry with the outcome denied

### Requirement: Parts that the cluster adds

The system SHALL check each designed part of the admitted pod, and SHALL check the parts that the cluster adds only when the runner pool sets the pod check `strict`.

#### Scenario: Sidecar with the default pod check

- **WHEN** a mutating admission adds a container and a volume that the design does not name, and the pool has the default pod check `designed`
- **THEN** the coordinator must accept the admitted pod when each designed container, volume and mount is there and unchanged

#### Scenario: Added part that changes a designed part

- **WHEN** a mutating admission adds a container with the name of a designed container, a container that mounts a designed volume, or a mount or an environment variable in a designed container that breaks a limit of ADR 434 decision 2
- **THEN** the coordinator must withhold the handoff and write an audit entry with the outcome denied, with each value of the pod check

#### Scenario: Strict pod check

- **WHEN** the pool sets the pod check `strict` and the admitted pod holds a container or a volume that the design does not name
- **THEN** the coordinator must withhold the handoff and write an audit entry with the outcome denied

#### Scenario: Effective pod check in the API

- **WHEN** a pool sets no pod check
- **THEN** the API must show the pod check `designed` for that pool

### Requirement: Workspace continuity

The system SHALL expose it to the tool and discard the workspace before the next operation.

#### Scenario: Workspace continuity

- **WHEN** preparation generates a file
- **THEN** the system must expose it to the tool and discard the workspace before the next operation

#### Scenario: Workspace reuse refused

- **WHEN** the pod template gives the checkout a volume that is not a new `emptyDir` on disk
- **THEN** the system must refuse the reuse, start from an empty checkout and write an audit entry with the outcome denied

### Requirement: Private controls

The system SHALL keep the helper session, private files and coordinator permissions outside the workload.

#### Scenario: Private controls

- **WHEN** the workload starts
- **THEN** the system must keep the helper session, private files and coordinator permissions outside the workload

#### Scenario: Private volume in the workload

- **WHEN** the pod template mounts the private volume of the helper or the coordinator identity in the workload
- **THEN** the coordinator must refuse the template before the create and write an audit entry with the outcome denied

### Requirement: Secrets volume

The system SHALL keep delivered credentials only on a memory-backed volume, separate from the checkout, for the life of one step.

#### Scenario: Secrets volume not in memory

- **WHEN** the secrets volume of the workload is not in memory
- **THEN** the system must make no handoff, end with exit code 67 and write an audit entry with the outcome denied

#### Scenario: Credential of an earlier step

- **WHEN** a later step of the same invocation looks for a credential that was delivered for an earlier step
- **THEN** the system must have deleted it at the end of the earlier step, and the checkout volume must hold no credential

### Requirement: Shared volume

The system SHALL read a file of the shared volume in the helper only when the file is a regular file with one link, at or below the size limit.

#### Scenario: Hostile file on the shared volume

- **WHEN** user code replaces a result or log file with a symbolic link, a hard link, a FIFO or a file above the size limit
- **THEN** the helper must refuse the file, read nothing through it and write an audit entry with the outcome denied

### Requirement: Pool limits

The system SHALL withhold handoff and report the mismatch.

#### Scenario: Pool limits

- **WHEN** admission changes the selected service account
- **THEN** the system must withhold handoff, report the mismatch and write an audit entry with the outcome denied

#### Scenario: Default service account for a preview

- **WHEN** a preview of an untrusted ref names no service account, or a service account whose identity lacks the flag "allowed for untrusted previews"
- **THEN** the coordinator must not use the default service account of the pool, refuse the create or run with no identity, and write an audit entry with the outcome denied

### Requirement: Handoff socket

The system SHALL give credentials to the workload only through the handoff socket of the helper, to a peer with the workload user ID and the key of the claim, during a step of the role `tool`.

#### Scenario: Handoff socket peer refused

- **WHEN** a peer with another user ID, a wrong key, a key above 128 bytes or no key within 5 seconds connects to the handoff socket
- **THEN** the helper must close the connection, give no credential and write an audit entry with the outcome denied

#### Scenario: Request outside a tool step

- **WHEN** a peer with the right user and key asks for credentials while no step of the role `tool` runs
- **THEN** the helper must give no credential and write an audit entry with the outcome denied

### Requirement: Evidence of termination

The system SHALL count a workload as ended only from a read of the Kubernetes API server.

#### Scenario: Evidence of termination

- **WHEN** the read of the pod by its name returns the pod with the recorded UID and a container with no terminated state, no container state, or an error other than NotFound
- **THEN** the system must count the pod as not ended, whatever the workload reports

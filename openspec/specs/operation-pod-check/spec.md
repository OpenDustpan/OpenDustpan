# operation-pod-check Specification

## Purpose
The coordinator is to check the pod of an operation after admission, before the handoff. No coordinator does this yet: the check exists in `launcher.CheckAdmittedPod`, and no user can start a job in this pod. This capability covers the parts that a mutating admission of the cluster adds: which parts the default pod check `designed` ignores, and which parts it refuses with the code `volume`. It does not cover the checks of a new pod template or the evidence of termination.

## Requirements

### Requirement: Mounts and environment variables that the cluster adds

With the pod check `designed`, the system SHALL ignore a read-only mount of a volume that the cluster added, and an environment variable that the cluster added, in a designed container of the pod of an operation. The system SHALL refuse the admitted pod with the code `volume` and a denied audit entry when such a part reaches a designed part. The strict pod check SHALL refuse each added part, with the codes that it had before this change.

#### Scenario: Cloud workload identity with the default pod check

- **WHEN** a mutating admission adds a projected volume, a read-only mount of it in `copy`, `helper` and `workload` outside each designed mount path, and environment variables with names that the design does not use, and the pool has the pod check `designed`
- **THEN** the coordinator must accept the admitted pod

#### Scenario: Added mount that reaches a designed part

- **WHEN** a mutating admission adds a mount in a designed container that mounts a designed volume, that is not read-only, that mounts a volume that is not in the pod, or whose path is, is inside, or holds a designed mount path
- **THEN** the coordinator must refuse the admitted pod with the code `volume` when the pool has the pod check `designed`, and must refuse it when the pool has the pod check `strict`

#### Scenario: Added environment variable with a designed name

- **WHEN** a mutating admission adds an environment variable in a designed container with the name of a designed environment variable, or with a name that is not valid
- **THEN** the coordinator must refuse the admitted pod with the code `volume` when the pool has the pod check `designed`, and must refuse it when the pool has the pod check `strict`

#### Scenario: Added part with a designed name

- **WHEN** a mutating admission adds a container or a volume with the name of a designed container or volume
- **THEN** the coordinator must refuse the admitted pod with the code `volume` when the pool has the pod check `designed`, and must refuse it when the pool has the pod check `strict`

#### Scenario: Changed designed part

- **WHEN** a mutating admission changes or deletes a designed environment variable, mount or field
- **THEN** the coordinator must refuse the admitted pod, with each value of the pod check

#### Scenario: Strict pod check with an added mount or environment variable

- **WHEN** the pool sets the pod check `strict` and a mutating admission adds a mount or an environment variable to a designed container
- **THEN** the coordinator must refuse the admitted pod with the code of the shared check that fails: `volume` for an added volume, `admitted-mismatch` for an added environment variable

# operation-job Specification

## Purpose
The pod of an operation is a short-lived Kubernetes pod with a helper, which keeps the job session, and a workload, which runs all user code. No user can start a job in this pod yet, because no coordinator creates it. This capability covers the checks of the pod template, of the admitted pod, of the files of the checkout and of the handoff socket, the pool setting `podCheck`, and the audit entry of each refusal that a runner reports. It stops before the dispatch of a job to the pod, the process that supervises the workload and the end of an operation.

## Requirements

### Requirement: Restricted pod template

`launcher.NewOperationPod` SHALL accept only a pod template in which the helper and the workload run as distinct users and groups that are not root, with no added capability and no persistent claim. It SHALL return a refusal with a code for any other template, so that no pod exists from it.

#### Scenario: Restricted admission

- **WHEN** the pod template gives the helper and the workload distinct users and groups that are not root, drops `ALL` capabilities, sets the `RuntimeDefault` seccomp profile and has only the designed volumes
- **THEN** the check must accept the template, and the checked pod must have no added capability and no persistent claim

#### Scenario: Template with a shared or host namespace

- **WHEN** the pod template sets `shareProcessNamespace`, `hostNetwork`, `hostPID`, `hostIPC`, a `hostPath` volume, a privileged container, an added capability, an image with no digest, an ephemeral container, a field or a volume that the design does not name
- **THEN** the check must refuse the template with a refusal code and return no pod

### Requirement: Parts that the cluster adds

`launcher.CheckAdmittedPod` SHALL check each designed part of the admitted pod, and SHALL refuse an ephemeral container with each pod check. It SHALL refuse another part that the cluster adds and that reaches no designed part only when the pod check is not `designed`. An empty or unknown pod check SHALL count as `strict`.

#### Scenario: Sidecar with the default pod check

- **WHEN** a mutating admission adds a container and a volume that the design does not name, and the pod check is `designed`
- **THEN** the check must accept the admitted pod when each designed container, volume and mount is there and unchanged

#### Scenario: Added part that changes a designed part

- **WHEN** a mutating admission adds a container with the name of a designed container, a container that mounts a designed volume, or a mount or an environment variable in a designed container that breaks a limit of ADR 434 decision 2
- **THEN** the check must refuse the admitted pod, with each value of the pod check

#### Scenario: Added ephemeral container

- **WHEN** the admitted pod holds an ephemeral container, and the pod check is `designed` or `strict`
- **THEN** the check must refuse the admitted pod with the code `volume`

#### Scenario: Strict pod check

- **WHEN** the pod check is `strict`, empty or unknown, and the admitted pod holds a container or a volume that the design does not name
- **THEN** the check must refuse the admitted pod

#### Scenario: Effective pod check in the API

- **WHEN** a pool sets no pod check
- **THEN** the API must show the pod check `designed` for that pool, and the work of a claim must carry `designed`

### Requirement: Workspace continuity

The checkout of the pod SHALL be a new `emptyDir` on disk that the helper and the workload share. `launcher.CheckEmptyCheckout` SHALL refuse a checkout that holds a file before the first step.

#### Scenario: Workspace continuity

- **WHEN** preparation writes a file to an empty checkout
- **THEN** a later read of the checkout must return the file, and the check for an empty checkout must refuse that checkout for the next operation

#### Scenario: Workspace reuse refused

- **WHEN** the pod template gives the checkout a volume that is not a `hostPath` volume and not a new `emptyDir` on disk (a `hostPath` volume gets the code `host-path`)
- **THEN** the check must refuse the template with the code `workspace-reuse`

### Requirement: Private controls

The pod template SHALL keep the private volume of the helper and the token of the pod outside the workload, and SHALL not mount the service account token automatically.

#### Scenario: Private controls

- **WHEN** the check accepts a pod template
- **THEN** the workload must mount only the checkout, the secrets volume, its home, the launcher as read-only and the handoff volume as read-only

#### Scenario: Private volume in the workload

- **WHEN** the pod template mounts the private volume of the helper or the token of the pod in the workload, or mounts the service account token automatically
- **THEN** the check must refuse the template with the code `private-volume`

### Requirement: Secrets volume

Delivered credentials SHALL be only on a memory-backed volume with a size limit, separate from the checkout, and only for the life of one step.

#### Scenario: Secrets volume not in memory

- **WHEN** the secrets volume of a pod template is an `emptyDir` that is not in memory or has no size limit (another kind of volume gets the code `volume`, and a `hostPath` volume the code `host-path`)
- **THEN** the check must refuse the template with the code `secrets-volume`

#### Scenario: Workload reports a secrets volume that is not in memory

- **WHEN** a peer with the user ID of the workload and the key of the claim reports on the handoff socket that the secrets volume is not in memory
- **THEN** the handoff server must give no credential, also to a later request, and its result must be the error of the exit code 67

#### Scenario: Credential of an earlier step

- **WHEN** a step ends and the launcher removes the directory of the step
- **THEN** the credential of that step must not be in the secrets volume during the next step, and the checkout must hold no credential

### Requirement: Shared volume

`launcher.ReadShared` SHALL read a file of the shared volume only when the file is a regular file with one link, at or below 16 MiB.

#### Scenario: Hostile file on the shared volume

- **WHEN** a result or log file is a symbolic link, a hard link, a FIFO or a file above the size limit
- **THEN** the read must refuse the file, return no data and name the check that failed

### Requirement: Pool limits

`launcher.CheckAdmittedPod` SHALL refuse an admitted pod whose service account differs from the checked pod. It SHALL also refuse one in which the image, the user, the designed mounts, the size limits or the security settings of a designed container or volume differ. A read-only mount that the cluster adds follows the pod check and the capability `operation-pod-check`.

#### Scenario: Pool limits

- **WHEN** admission changes the selected service account
- **THEN** the check must refuse the admitted pod with the code `admitted-mismatch`

#### Scenario: Default service account for a preview

- **WHEN** a preview of an untrusted ref names no service account, or a service account that the list of accounts for untrusted previews does not hold
- **THEN** `runner.ServiceAccountForOperation` must return an error and no service account, and must not use the default service account of the pool

### Requirement: Handoff socket

The handoff server SHALL give credentials only to a peer with the workload user ID and the key of the claim, during a step of the role `tool`.

#### Scenario: Handoff socket peer refused

- **WHEN** a peer with another user ID, a wrong key, a line above 128 bytes or no key within 5 seconds connects to the handoff socket
- **THEN** the handoff server must close the connection, give no credential and count the refusal by its reason

#### Scenario: Request outside a tool step

- **WHEN** a peer with the right user and key asks for credentials while no step of the role `tool` runs
- **THEN** the handoff server must give no credential and count the refusal with the reason `step`

### Requirement: Evidence of termination

`launcher.CheckPodEnded` SHALL count a pod as ended only from a read of the Kubernetes API server.

#### Scenario: Evidence of termination

- **WHEN** the read of the pod by its name returns the pod with the recorded UID and a container with no terminated state, returns no state of a designed container, or fails with an error other than NotFound
- **THEN** the check must count the pod as not ended, and it must take no report of the workload as an input

### Requirement: Record of a refusal

The server SHALL accept the release reason `operation-pod-refused` only with a known refusal code and no exit code. It SHALL release the claim, add 1 to the count of refusals of the phase and write one audit entry `claim-refused` with the outcome denied and the code. For the refusals that a step end counts, the server SHALL write one audit entry with the outcome denied that names each reason and its count.

#### Scenario: Refused pod recorded

- **WHEN** a runner releases a claim with the reason `operation-pod-refused` and a refusal code of `launcher.PodRefusalCodes`
- **THEN** the server must release the claim and write one audit entry with the outcome denied, the reason and the code

#### Scenario: Unknown refusal code

- **WHEN** a runner releases a claim with the reason `operation-pod-refused` and an unknown code, no code or an exit code
- **THEN** the server must answer 400, release nothing and write no `claim-refused` entry

#### Scenario: Refusals of a step

- **WHEN** a step end counts refused connections of the handoff socket or refused files of the shared volume
- **THEN** the server must write one audit entry with the outcome denied that names each reason and its count

#### Scenario: Secrets volume refusal recorded

- **WHEN** a runner releases a claim with the reason `launcher-exit` and the exit code 67
- **THEN** the server must write one audit entry `claim-refused` with the outcome denied and the exit code

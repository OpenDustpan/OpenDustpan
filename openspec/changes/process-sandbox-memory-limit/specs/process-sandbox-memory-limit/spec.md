## ADDED Requirements

### Requirement: The runner API advertises if the sandbox enforces a memory limit

An entry of the runner list SHALL have the field `memoryLimit`. Its value SHALL be `sandbox` for a runner with the isolation `kubernetes`, `gvisor` or `firecracker`, and `unsupported` for each other isolation, including `process`. The server SHALL derive the value from the stored isolation of the runner, and SHALL NOT take it from the runner.

#### Scenario: a process runner
- **WHEN** an administrator lists the runners of a pool with a runner that joined with the isolation `process`
- **THEN** its entry has `"memoryLimit": "unsupported"`

#### Scenario: a gVisor runner
- **WHEN** an administrator lists the runners of a pool with a runner that joined with the isolation `gvisor`
- **THEN** its entry has `"memoryLimit": "sandbox"`

#### Scenario: an isolation that the server does not know
- **WHEN** a restore wrote a runner with an isolation that this release of the server does not know
- **THEN** its entry has `"memoryLimit": "unsupported"`

### Requirement: The runner refuses a sandbox memory cap for process

The runner SHALL refuse startup when the operator requests a memory cap for a sandbox with the isolation `process`. The error SHALL name `MemoryMax=` and `TasksMax=`.

#### Scenario: a process runner requests a sandbox memory cap
- **WHEN** the operator starts the runner with the isolation `process` and requests a memory cap for a sandbox
- **THEN** the runner refuses startup and the error names `MemoryMax=` and `TasksMax=`

### Requirement: A pool that requires enforced per-workload limits selects a capable sandbox

The runner guide SHALL state that `process` has no memory limit of its own. It SHALL state that systemd `MemoryMax=` and `TasksMax=` limit the runner service and its steps together, and that the service budget is shared. It SHALL state that a pool that requires enforced per-workload limits selects `kubernetes`, `gvisor` or `firecracker`.

#### Scenario: the guide states the shared budget and the pool rule
- **WHEN** a pool administrator reads `docs/guides/runner-pools.md` to select an isolation for enforced per-workload memory limits
- **THEN** the guide names `kubernetes`, `gvisor` and `firecracker` as capable, says that `process` shares the service budget with `MemoryMax=` and `TasksMax=`, and says that the budget is shared

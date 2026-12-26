## ADDED Requirements

### Requirement: The API shows if the sandbox of a runner has a memory limit

An entry of the runner list SHALL have the field `memoryLimit`. Its value SHALL be `sandbox` for a runner with the isolation `kubernetes`, `gvisor` or `firecracker`, and `none` for each other isolation. The server SHALL derive the value from the stored isolation of the runner, and SHALL NOT take it from the runner.

#### Scenario: a process runner
- **WHEN** an administrator lists the runners of a pool with a runner that joined with the isolation `process`
- **THEN** its entry has `"memoryLimit": "none"`

#### Scenario: a gVisor runner
- **WHEN** an administrator lists the runners of a pool with a runner that joined with the isolation `gvisor`
- **THEN** its entry has `"memoryLimit": "sandbox"`

#### Scenario: an isolation that the server does not know
- **WHEN** a restore wrote a runner with an isolation that this release of the server does not know
- **THEN** its entry has `"memoryLimit": "none"`

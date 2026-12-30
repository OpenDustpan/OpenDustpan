# process-sandbox-host-network Specification

## Purpose
Show the operator of a runner pool which network the steps of each runner use.
Steps of the isolation `process` use the network of the machine of the runner.

## Requirements

### Requirement: The API names the network of a runner

An entry of the runner list SHALL have the field `network`. Its value SHALL be `separate` for a runner with the isolation `kubernetes`, `gvisor` or `firecracker`, and `host` for each other isolation. The server SHALL derive the value from the stored isolation of the runner, and SHALL NOT take it from the runner.

#### Scenario: a process runner
- **WHEN** an administrator lists the runners of a pool with a runner that joined with the isolation `process`
- **THEN** its entry has `"network": "host"`

#### Scenario: a gVisor runner
- **WHEN** an administrator lists the runners of a pool with a runner that joined with the isolation `gvisor`
- **THEN** its entry has `"network": "separate"`

#### Scenario: an isolation that the server does not know
- **WHEN** a restore wrote a runner with an isolation that this release of the server does not know
- **THEN** its entry has `"network": "host"`

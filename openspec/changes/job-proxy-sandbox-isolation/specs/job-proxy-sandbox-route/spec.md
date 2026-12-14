## ADDED Requirements

### Requirement: One proxy as only exit

For a claim of a unit with proxy rules on `firecracker` or `gvisor` isolation, the coordinator SHALL give the sandbox one route, to the job proxy of the claim, and SHALL drop each other packet of the sandbox, DNS included.

#### Scenario: Direct connection from a step
- **WHEN** a step of such a claim opens a direct TCP connection to a host that is not the proxy
- **THEN** the connection fails and the packet is dropped.

### Requirement: Isolation probe

Before the first step of such a claim, the launcher SHALL try to open a direct TCP connection to the server, with a limit of 2 seconds.

#### Scenario: Probe connection opens
- **WHEN** the direct connection opens
- **THEN** the launcher runs no step, reports the phase failed with the reason `network-not-isolated` and ends with exit code 72.

#### Scenario: Probe result is not a positive drop signal
- **WHEN** the direct connection is refused, the host is unreachable, the address is not an IP literal, a DNS lookup fails, the context of the claim ends, or the dial fails with an error the probe does not know
- **THEN** the probe does not report isolated, and the launcher runs no step, reports the phase failed with the reason `network-not-isolated` and ends with exit code 72.

#### Scenario: Probe result is a positive drop signal
- **WHEN** the dial reaches the 2-second limit while the context of the claim is live, or fails with "network is unreachable"
- **THEN** the probe reports isolated and the launcher runs the phase.

### Requirement: No proxy rules on process isolation

A unit with proxy rules SHALL NOT run on `process` isolation.

#### Scenario: Unit with proxy rules on a process pool
- **WHEN** a unit with proxy rules starts on a pool that allows only `process` isolation
- **THEN** the start fails with `runner.ErrIsolation` that names the unit.

### Requirement: Route stays on proxy restart

A restart of the job proxy SHALL NOT remove the route or the drop of the sandbox.

#### Scenario: Proxy restarts
- **WHEN** the proxy of a claim restarts during a phase
- **THEN** the phase fails and the sandbox still has no direct route.

### Requirement: Least right for the route

The route step SHALL need no right beyond `CAP_NET_ADMIN` in the network namespace of the sandbox, and the proxy SHALL run as a user of its own with no capability.

#### Scenario: Missing right
- **WHEN** the runner lacks the right to set the route
- **THEN** the claim ends failed before any step starts and the message names the missing right.

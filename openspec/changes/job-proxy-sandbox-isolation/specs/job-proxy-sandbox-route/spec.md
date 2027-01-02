## ADDED Requirements

### Requirement: No network in a proxied sandbox

For a claim of a unit with proxy rules on `firecracker` or `gvisor` isolation, the sandbox SHALL have no network interface other than loopback, and SHALL reach the job proxy of the claim only through one Unix socket or one vsock port.

#### Scenario: Direct connection from a step
- **WHEN** a step of such a claim opens a direct TCP connection or sends a UDP packet to a host
- **THEN** the connection fails with "network is unreachable".

#### Scenario: Socket of another claim
- **WHEN** a step of one claim connects to the socket path of another claim
- **THEN** the connection fails.

#### Scenario: Claim with no proxy rules
- **WHEN** a claim has no proxy rules
- **THEN** the sandbox keeps its network and gets no proxy socket.

### Requirement: Loopback forwarder

Before the first step of such a claim, the launcher SHALL run a forwarder in the sandbox that listens on a loopback TCP address and copies each connection to the socket or the vsock port of the claim. The proxy variables of the steps SHALL name the address of the forwarder.

#### Scenario: Request through the forwarder
- **WHEN** a step sends a CONNECT for an allowed host to the address in its proxy variables
- **THEN** the request reaches the job proxy of the claim over the socket, and the proxy applies the rules of the claim.

#### Scenario: Address that is not loopback
- **WHEN** the forwarder gets an address that is not a loopback IP literal and a port
- **THEN** the forwarder does not start, and the claim ends failed before any step starts with a message that names the address.

#### Scenario: Socket missing
- **WHEN** the socket path or the vsock port of the claim does not answer
- **THEN** the claim ends failed before any step starts with a message that names the path or the port.

#### Scenario: Vsock port that is not valid
- **WHEN** the forwarder gets a vsock port that is not a decimal number from 1024 to 1073741823 or from 2147483648 to 4294967294, or a vsock port and a socket path
- **THEN** the forwarder does not start.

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

### Requirement: No network on proxy restart

A restart of the job proxy SHALL NOT give the sandbox a network.

#### Scenario: Proxy restarts
- **WHEN** the proxy of a claim restarts during a phase
- **THEN** the phase fails and the sandbox still has no network interface other than loopback.

### Requirement: No network right on the host

The runner SHALL need no `CAP_NET_ADMIN` for a claim with proxy rules, and the proxy SHALL run as a user of its own with no capability.

#### Scenario: Runner without the network right
- **WHEN** the runner runs without `CAP_NET_ADMIN` and starts a claim with proxy rules on `gvisor`
- **THEN** the probe reports isolated and a request to an allowed host passes through the proxy.

### Requirement: Runner-only export

The packages that the runner calls SHALL be under `pkg/runner/runneronly/`, and each package doc SHALL say that the package is for the runner of OpenDustpan only, is not for direct integration, and can change in any release without notice.

#### Scenario: Package doc
- **WHEN** a person runs `go doc` on a package under `pkg/runner/runneronly/`
- **THEN** the first paragraph says that the package is for the runner only and can change without notice.

### Requirement: The host service manager starts one proxy per claim

For a gVisor or Firecracker claim with proxy rules, the coordinator SHALL request a fresh proxy from a fixed service slot. It SHALL verify the peers, release and claim before handoff. The runner SHALL have no user switching or arbitrary service management privileges.

#### Scenario: Two slots are busy
- **WHEN** two slots serve concurrent claims
- **THEN** each uses its own unprivileged identity distinct from both runner and step identities

#### Scenario: A slot fails or restarts
- **WHEN** the slot cannot prove its identity or lacks a clean start after a crash
- **THEN** the coordinator sends no handoff, counts no capacity for that slot and starts no step there

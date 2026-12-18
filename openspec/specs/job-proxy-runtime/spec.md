# job-proxy-runtime Specification

## Purpose
The job proxy of a claim starts only for a unit that has proxy rules. It refuses a host that no proxy rule names, refuses an address that the outbound guard denies, and writes a blocked line with a fixed reason. The coordinator fails the claim when the proxy does not start, and the phase fails closed when the proxy stops.

## Requirements

### Requirement: No proxy without rules

When a unit has no proxy rules, the job proxy SHALL not start for its jobs.

#### Scenario: Unit without proxy rules
- **WHEN** a job runs on a unit with no proxy rules
- **THEN** no job proxy starts and sandbox routing stays unchanged.

### Requirement: Cross-claim isolation

While two proxied claims run, the job proxy of a claim SHALL accept the session of its own claim only.

#### Scenario: Credential of another claim
- **WHEN** the job proxy of claim B receives a request that carries the session credential of claim A
- **THEN** the proxy refuses the request, opens no upstream connection and writes the blocked line with a fixed reason.

### Requirement: Proxy rule load

When the coordinator starts the job proxy, the coordinator SHALL load the joined proxy rule sets of the unit from the claim assignment.

#### Scenario: Rules at claim start
- **WHEN** the coordinator starts the job proxy
- **THEN** the proxy refuses hosts outside that joined set.

#### Scenario: Stale proxy
- **WHEN** the coordinator cannot deliver the joined proxy rule sets
- **THEN** the claim fails before steps start.

### Requirement: Server reach through tunnel

While a proxied phase runs, the job proxy SHALL allow launcher and tool traffic to the server host only through a built-in tunnel rule.

#### Scenario: Launcher reaches server
- **WHEN** the launcher polls the server during a proxied phase
- **THEN** the launcher reaches the server host through the tunnel and keeps its own TLS check.

### Requirement: Proxy start failure

If the job proxy fails to start, then the coordinator SHALL fail the claim before any step starts.

#### Scenario: Proxy fails to start
- **WHEN** the coordinator cannot start the job proxy
- **THEN** the claim ends failed before any step starts.

### Requirement: Proxy loss mid-phase

If the job proxy stops during a phase, then the job proxy SHALL fail pending and new requests closed with no direct fallback.

#### Scenario: Proxy stops
- **WHEN** the job proxy stops during a phase
- **THEN** in-flight requests fail closed and the phase ends failed.

### Requirement: Launcher tunnel loss

If the job proxy stops while the launcher polls through the tunnel, then the launcher SHALL fail the poll closed.

#### Scenario: Poll during proxy loss
- **WHEN** the job proxy stops while the launcher polls the server
- **THEN** the poll fails closed and the phase ends failed with no direct server dial from steps.

### Requirement: Unnamed host refused

When a job requests a host that no proxy rule names, the job proxy SHALL refuse the request before any upstream connection.

#### Scenario: Unknown host
- **WHEN** a job sends CONNECT for a host that no proxy rule names
- **THEN** the proxy answers 403 before any upstream connection and writes the blocked line with host and path.

### Requirement: Request identity check

When the SNI or Host header differs from the CONNECT host, the job proxy SHALL refuse the connection.

#### Scenario: Mismatched identity
- **WHEN** the SNI or Host header of a tunnel request differs from the CONNECT host
- **THEN** the proxy refuses the connection without an upstream dial.

### Requirement: Non-canonical path

When a request carries a path that is not canonical, the job proxy SHALL refuse the request without normalization.

#### Scenario: Dot segments
- **WHEN** a request carries a path that is not canonical
- **THEN** the proxy refuses the request and logs the host with a fixed reason and no raw path.

### Requirement: Denied address refused

When a tunnel host resolves to an address that the outbound guard denies, the job proxy SHALL refuse the connection to that address.

#### Scenario: Resolved denied address
- **WHEN** a named tunnel host resolves to an address that the outbound guard denies
- **THEN** the proxy refuses the request and writes the blocked line with host and path.

### Requirement: Bound dial

When the job proxy dials a tunnel host, the job proxy SHALL connect only to a resolved address that it checked with the outbound guard.

#### Scenario: Checked address dialed
- **WHEN** a tunnel request passes the proxy rule and guard checks
- **THEN** the proxy connects only to an address that it checked.

#### Scenario: Mixed addresses
- **WHEN** a host resolves to one allowed and one denied address (one DNS answer is not allowed)
- **THEN** the guard refuses the whole host, the proxy dials no address of that host, and it never dials a denied or unchecked address.

### Requirement: No rebind between check and connect

When the connect address differs from the guard-checked address, the job proxy SHALL refuse the dial.

#### Scenario: Rebound address
- **WHEN** the address at connect time differs from the checked address or maps to a denied range
- **THEN** the dial fails closed and the proxy writes the blocked line.

### Requirement: Upstream proxy carries connection

Where a pool names an upstream proxy, the job proxy SHALL still apply the outbound guard to the resolved address of each rule host.

#### Scenario: Guard still applies
- **WHEN** a pool names an upstream proxy for a proxied phase
- **THEN** the proxy checks the resolved rule host with the outbound guard and opens the upstream connection only on allow.

### Requirement: Fixed reasons

When the job proxy refuses or fails a request, the job proxy SHALL label it with one fixed reason from its reason map.

#### Scenario: Fixed reason used
- **WHEN** the job proxy refuses or fails a request
- **THEN** the blocked line carries one value from the fixed reason map and no library error text.

### Requirement: Blocked line in job log

When the job proxy refuses a request, the job proxy SHALL write blocked by the job proxy with the host and the path to the job log.

#### Scenario: Blocked request logged
- **WHEN** the job proxy refuses a request
- **THEN** the job log holds blocked by the job proxy with the host and the canonical path, a fixed reason, and no header, body, query value, or credential.

#### Scenario: Hostile log value
- **WHEN** a refused request carries line breaks or a non-canonical path
- **THEN** the log holds one line with stripped line breaks and no raw non-canonical path.

### Requirement: Slow and idle peers end on the limits

The job proxy SHALL answer 504 with the record reason `timeout` when a host sends no response header before the response header limit, and SHALL end an inspected connection that moves no byte after its TLS handshake. The tests of these limits SHALL run on a fake clock, so that a stall of the test process cannot pass a limit of another phase of the connection.

#### Scenario: Slow host
- **WHEN** a host does not answer a request through an inspect rule before the response header limit
- **THEN** the client gets 504 and the record of the request has the reason `timeout`

#### Scenario: Idle inspected connection
- **WHEN** a client finishes the TLS handshake of an inspected connection and then sends no byte
- **THEN** the job proxy ends the connection

#### Scenario: Stall of the test process
- **WHEN** the test process stops for longer than a limit during the CONNECT or a TLS handshake
- **THEN** the fake clock does not move during the stop, and the test result does not change

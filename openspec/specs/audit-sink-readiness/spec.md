# audit-sink-readiness Specification

## Purpose
An API instance leaves the load balancer when an audit sink falls behind or when the audit chain gate cannot admit writes, and names the reason.

## Requirements

### Requirement: Lag gates readiness

While the oldest entry that waits for an audit sink is older than 300 s on the clock of the database, the server SHALL report the api component not ready with the reason sink-lag. The worker component SHALL stay ready, because it ships the entries.

#### Scenario: Lag marks not ready
- **WHEN** shared sink cursor lag passes 300 s
- **THEN** readiness reports not ready with reason sink-lag until lag clears plus 30 s debounce

#### Scenario: Unknown lag marks not ready
- **WHEN** the server cannot read the clock of the database or the cursor of a sink
- **THEN** readiness reports not ready with reason sink-lag

#### Scenario: Chain gate feeds readiness
- **WHEN** the server cannot read the stored audit chain state, or the state is not `on` or `off`, or the setting of the process differs from it with no change that waits for approval
- **THEN** readiness reports not ready with reason chain-gate

#### Scenario: Flap holds not ready
- **WHEN** shared cursor lag clears within 30 s of a not-ready verdict
- **THEN** readiness stays not ready for 30 s after clear

### Requirement: Bound visible

While an audit sink is configured, the server SHALL show the limit of 300 s in the installation settings as `audit-sink-max-lag-seconds`, and in the capabilities as `auditSinkMaxLagSeconds` for a caller who may read them.

#### Scenario: Effective bound shown
- **WHEN** a caller with `caller:read` reads the capabilities of a server with an audit sink
- **THEN** the answer holds `auditSinkMaxLagSeconds` with the value 300

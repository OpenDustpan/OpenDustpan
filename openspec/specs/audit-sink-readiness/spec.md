# audit-sink-readiness Specification

## Purpose
An API instance leaves the load balancer when an audit sink falls behind or when the audit chain gate cannot admit writes, and names the reason.

## Requirements

### Requirement: Lag gates readiness

While the oldest entry that waits for an audit sink is older than 300 s on the clock of the database, the server SHALL report the api component not ready with the reason sink-lag. The worker component SHALL stay ready, because it ships the entries.

#### Scenario: Lag marks not ready
- **WHEN** shared sink cursor lag passes 300 s
- **THEN** readiness reports not ready with reason sink-lag until lag clears plus 30 s debounce

#### Scenario: Chain gate feeds readiness
- **WHEN** the server cannot read the stored audit chain state, or the state is not `on` or `off`, or the setting of the process differs from it with no change that waits for approval
- **THEN** readiness reports not ready with reason chain-gate

#### Scenario: Flap holds not ready
- **WHEN** shared cursor lag clears within 30 s of a not-ready verdict
- **THEN** readiness stays not ready for 30 s after clear

### Requirement: Bound visible

Where audit sink lag applies, the server SHALL expose 300 s as the effective value of the NEW setting `audit-sink-max-lag-seconds`.

#### Scenario: Effective bound shown
- **WHEN** console reads capabilities during sink lag
- **THEN** capabilities answer holds 300 s as effective value of the NEW setting `audit-sink-max-lag-seconds`

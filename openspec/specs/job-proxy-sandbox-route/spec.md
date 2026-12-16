# job-proxy-sandbox-route Specification

## Purpose
A runner operator can rely on the launcher to require evidence of isolation before a job step starts.

## Requirements

### Requirement: Evidence for a probe timeout

The launcher SHALL accept a timeout as proof of isolation only when the dial reports a deadline error, the probe deadline has expired and the claim context remains live. A DNS error SHALL never count as a timeout.

#### Scenario: An error arrives as the timer fires

- **WHEN** the probe timer expires before the launcher inspects a refusal, host-unreachable error, DNS error, canceled dial or unknown failure
- **THEN** the launcher stops before the step and reports `network-not-isolated` with exit code 72.

#### Scenario: An earlier timeout

- **WHEN** the dial reports a deadline error before the probe limit
- **THEN** the launcher treats isolation as unproved and starts no step.

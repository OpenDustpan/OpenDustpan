# job-proxy-pool-network Specification

## Purpose
The job proxy opens a private address of a tunnel host only inside a range that the runner pool allows.

## Requirements

### Requirement: Private ranges from pool

When a tunnel host resolves to a private address, the job proxy SHALL open it only inside a range that the runner pool allows.

#### Scenario: Private host outside range
- **WHEN** a tunnel host resolves to a private address outside the ranges that the pool allows
- **THEN** the proxy refuses the connection.

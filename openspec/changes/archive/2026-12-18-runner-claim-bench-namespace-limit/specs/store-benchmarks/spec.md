## ADDED Requirements

### Requirement: A store benchmark runs at any iteration count

A store benchmark SHALL run for any `b.N` that the Go benchmark runner picks. A benchmark that queues jobs SHALL keep each namespace at or below `job.MaxOpenPerNamespace` jobs that are not terminal, and SHALL make the setup outside the timer.

#### Scenario: Runner claim above the open-job limit
- **WHEN** `BenchmarkRunnerClaim` runs with `-benchtime 2500x`
- **THEN** it passes and reports a time, bytes and allocations for each claim

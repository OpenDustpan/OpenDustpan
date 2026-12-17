# job-proxy-sandbox-route Specification

## Purpose
A runner operator can rely on the launcher to require evidence of isolation before a job step starts. Before the first step of a proxied claim, the launcher dials the server directly and accepts only a positive sign of a drop: the probe limit ends the dial, or the kernel answers that the network is unreachable. Any other result stops the claim with `network-not-isolated` and exit code 72. The runner adapter and the proof that the real sandbox drops the packets are in `job-proxy-sandbox-isolation`.

## Requirements

### Requirement: Evidence for a probe timeout

The launcher SHALL accept a timeout as proof of isolation only when the dial reports a deadline error (`context.DeadlineExceeded` or `os.ErrDeadlineExceeded`), the clock of the probe is at or after the dial deadline, the cause of the dial context is the probe limit and the claim context remains live. A DNS error SHALL never count as a timeout.

The probe is security code. Each layer stops a false proof alone and has its own hostile test:

- The IP literal check refuses an address that is not an IP address and a port: `TestProbeAddressRefused`.
- The parent context check refuses a sign of a drop after the claim context ended: `TestProbeFailsClosed/{canceled,expired}_parent_with_an_unreachable_network`.
- The DNS check refuses a DNS error, also one that wraps a deadline error: `TestProbeLateFailure/DNS_timeout`.
- The deadline check accepts the socket deadline error of a real dialer: `TestProbeDropSigns/socket_deadline_before_the_context_timer`. It refuses a deadline error before the dial deadline: `TestProbeDeadlineNotConfirmed/{socket,context}_deadline_before_the_probe_limit` and `TestProbeFailsClosed/timeout_before_the_probe_limit`. It refuses a deadline whose cause is not the probe limit: `TestProbeDeadlineNotConfirmed/parent_ends_during_the_wait`.
- The launcher refusal ends the claim with exit code 72 and runs no step: `TestProbeIsolationFailsClosed` and `TestRunModeStopsOnAFailedProbe`.

#### Scenario: An error arrives as the timer fires

- **WHEN** the probe timer expires before the launcher inspects a refusal, host-unreachable error, DNS error, canceled dial or unknown failure
- **THEN** the launcher stops before the step and reports `network-not-isolated` with exit code 72.

#### Scenario: An earlier timeout

- **WHEN** the dial reports a deadline error before the probe limit
- **THEN** the launcher treats isolation as unproved and starts no step.

#### Scenario: A socket deadline at the probe limit

- **WHEN** the dial returns `os.ErrDeadlineExceeded` at the dial deadline, before the context timer fires, and the claim context is live
- **THEN** the launcher accepts the drop and runs the phase.

#### Scenario: The claim context ends during the wait

- **WHEN** the dial reports a deadline error and the claim context ends before the dial context ends with the probe limit
- **THEN** the launcher treats isolation as unproved and starts no step.

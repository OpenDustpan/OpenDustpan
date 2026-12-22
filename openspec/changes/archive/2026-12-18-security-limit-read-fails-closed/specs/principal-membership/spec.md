## ADDED Requirements

### Requirement: removal-alert-limits-read-fails-closed

When the server cannot read valid removal alert limits, it SHALL still count each removal over a window of 24 hours, SHALL decide no alert, SHALL NOT use the default limits in place of the values, and SHALL write one ERROR log line and one audit entry of the failed read. A store without the ports of the alert SHALL turn the alert off with one WARN log line at start.

#### Scenario: Reader error
- **WHEN** a sign-in removes a member and the read of the removal alert settings fails
- **THEN** the server stores the removal, writes no alert, writes one ERROR log line, writes one audit entry in the scope `@server` with the action `principal:mass-removal-alert`, the object `setting:principal.removalAlertCount`, the kind `security` and the outcome `failure`, and records the failed alert

#### Scenario: Alert after the read works again
- **WHEN** nine removals were counted while the read failed and the tenth removal comes after the read works with a count limit of 10
- **THEN** the server writes the alert

#### Scenario: Store without the ports of the alert
- **WHEN** the server starts with a store that keeps no removal log, no member count or no notification outbox
- **THEN** the server writes one WARN log line that names each missing port, and the alert is off

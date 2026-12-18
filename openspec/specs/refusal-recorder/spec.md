# refusal-recorder Specification

## Purpose
Define how the refusal recorder writes the audit entry of a refused request when the audit store fails. The recorder pauses its appends after repeated failures, keeps counting every refusal, and writes the counts when an append works again. It does not change the answer to the caller, and it does not cover the limit on repeated denials of the shared denial limiter.

## Requirements

### Requirement: append-backoff

When the audit store fails three appends in a row, the refusal recorder SHALL pause all its appends for one second, and SHALL double the pause after each failed probe up to 15 seconds. A paused refusal SHALL stay in the count of the limiter, and the recorder SHALL write one log line for each pause. The answer to the caller SHALL stay a refusal.

#### Scenario: A store that is down
- **WHEN** the audit store fails and many requests are refused
- **THEN** the store gets three appends, the log holds one line about the pause, and each refusal is a refusal

#### Scenario: The store recovers
- **WHEN** the pause ends and the probe append works
- **THEN** the first entry carries the count of the refusals that wrote no entry, and the back-off ends

#### Scenario: A window ends in a pause
- **WHEN** the window of a key ends while the appends are paused
- **THEN** the count of that window is written when an append works

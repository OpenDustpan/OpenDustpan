## ADDED Requirements

### Requirement: The loop polls only after the check of the program
When the program gives a check, the loop SHALL call it before it signs each poll. After an error of the check, the loop SHALL send no poll, SHALL write a log record, and SHALL wait with the backoff of a failed poll before it calls the check again. The heartbeats and the running claims SHALL go on. A drain and the end of the context of the loop SHALL end the context of the check, and the loop SHALL then send no poll, whatever the check returns.

#### Scenario: The host is not ready
- **WHEN** the check fails two times and then succeeds
- **THEN** the loop sends its first poll after the third check

#### Scenario: A drain during the check
- **WHEN** the program or the server drains the loop while the check runs
- **THEN** the context of the check ends, and the loop ends with no poll

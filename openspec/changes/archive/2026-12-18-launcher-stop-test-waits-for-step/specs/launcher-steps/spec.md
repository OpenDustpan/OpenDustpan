## ADDED Requirements

### Requirement: The stop test stops a running step

The test that proves the stop of a running step SHALL send the stop signal only after the process of the step runs, and SHALL NOT use a wall-clock timer to choose that moment.

#### Scenario: Stop of a running step
- **WHEN** the launcher gets the stop signal while the process of a step runs
- **THEN** the step ends with the exit code of SIGINT and the launcher reports the stop message

#### Scenario: Slow start of the launcher
- **WHEN** the launcher needs a long time to reach the process start of the step
- **THEN** the test sends no stop before the process runs, and the test result does not change

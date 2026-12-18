## ADDED Requirements

### Requirement: Report of the helper flag shows the thread that set it

The report program that the tests start as the sweep helper SHALL read the flag `NoNewPrivs` of the thread that set `PR_SET_NO_NEW_PRIVS`, because the flag is an attribute of one thread. The tests SHALL still require `NoNewPrivs=1`.

#### Scenario: The runtime moves the goroutine of the report
- **WHEN** the Go runtime runs the report program on a thread other than the main thread
- **THEN** the report shows `NoNewPrivs=1`, and the tests pass

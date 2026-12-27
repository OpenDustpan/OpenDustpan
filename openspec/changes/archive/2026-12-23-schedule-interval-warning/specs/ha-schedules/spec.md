## ADDED Requirements

### Requirement: A changed interval is recorded

When a server start replaces the stored interval of a schedule with another interval, the server SHALL log one warning and SHALL write one audit entry in the scope `@server`, each with the schedule, the old interval, the new interval and the instance ID. The entry and the change SHALL commit together.

#### Scenario: A start with another interval
- **WHEN** the row of a schedule holds 7 hours, and an instance that runs this schedule each hour starts
- **THEN** its log has one warning, and `@server` has one entry with the action `server:change-schedule-interval`, the change from `7h0m0s` to `1h0m0s` and a reason

#### Scenario: A start with the stored interval
- **WHEN** an instance with the stored interval starts
- **THEN** the server logs no warning and writes no entry

#### Scenario: Several starts at the same time
- **WHEN** 8 callers on 2 PostgreSQL stores ensure one schedule with the same new interval at the same time
- **THEN** exactly one call answers the old interval, and the log has one entry

#### Scenario: The entry cannot be stored
- **WHEN** the store refuses the audit entry
- **THEN** the interval in the row does not change

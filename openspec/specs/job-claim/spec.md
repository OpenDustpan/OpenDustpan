# job-claim Specification

## Purpose
Define how the durable claimer reports the operations that one claim skips past its bound. The skip count goes to an observer, and the server shows it as a counter on the metrics route. A claim that gives a phase back after a read error writes a denied audit entry, with a count, through the shared denial limiter.

## Requirements

### Requirement: bound-count

When operations exceed the poll bound of 64, the server SHALL count each skipped operation in the poll-bound skip metric.

#### Scenario: Poll bound reached
- **WHEN** operations exceed the poll bound of 64
- **THEN** each skipped operation is counted in the poll-bound skip metric and logged with its job reference

### Requirement: give-back-audit

When a claim gives a phase back after a read error of the job, of the namespace fence or of the gates, the server SHALL write one denied audit entry for each job, cause and window, through the shared denial limiter. The entry SHALL carry the count of the give-backs that it stands for, and no give-back SHALL leave the count: a count whose entry fails to append SHALL stay for a later entry, and the flush at shutdown SHALL write the counts that no entry carries.

#### Scenario: One give-back
- **WHEN** a claim gives a phase back after a read error
- **THEN** the server writes one entry with the outcome denied, the code of the cause and the count 1

#### Scenario: A burst of polls
- **WHEN** polls give the same job back many times in one window
- **THEN** the server writes one entry in the window, and the next entry of the job and the cause carries the count of the others

#### Scenario: A failed append
- **WHEN** the append of the entry fails
- **THEN** the claim is still given back, and the next entry carries the count of the failed one

#### Scenario: A failed append of an earlier window
- **WHEN** the entry that carries the count of a window that ended fails to append
- **THEN** a later entry carries that count

#### Scenario: The server stops
- **WHEN** the server stops with a signal and the counter holds counts that no entry carries
- **THEN** the flush at shutdown writes them in the scope `@server`

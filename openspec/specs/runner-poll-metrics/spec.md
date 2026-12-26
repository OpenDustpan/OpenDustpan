# runner-poll-metrics Specification

## Purpose

A runner poll examines a bounded number of the matching jobs that wait for a runner. This spec gives the counter that shows an operator how many matching jobs were beyond that bound. The counter adds up the polls, so the same waiting job can count again in the next poll. It stops at this count: it is not the length of the queue, it does not name the jobs or the pool, and it does not cover why a runner matches no job.

## Requirements

### Requirement: Skip counter

A matching job is a job whose durable operation a poll of the runner can claim. Such a job waits for a runner, normally in the state dispatched. When a runner poll finds more than 64 matching jobs that wait for a runner, the server SHALL add the number of jobs beyond the first 64 to the skip counter. The server SHALL take the count one time for each claim attempt, before the poll takes work, and SHALL count at most 1,024 matching jobs.

#### Scenario: More jobs than the bound
- **WHEN** 70 matching jobs wait for a runner and a runner polls
- **THEN** the skip counter increases by 6

#### Scenario: Fewer jobs than the bound
- **WHEN** 10 matching jobs wait for a runner and a runner polls
- **THEN** the skip counter does not change

#### Scenario: More jobs than the count limit
- **WHEN** 2,000 matching jobs wait for a runner and a runner polls
- **THEN** the skip counter increases by 960, because a poll counts at most 1,024 matching jobs

### Requirement: Failed poll adds nothing

If the claim of a runner poll fails with an error other than no work, or the count of the matching jobs fails, then the server SHALL NOT change the skip counter. A failed count SHALL NOT stop the claim.

#### Scenario: Claim fails
- **WHEN** 70 matching jobs wait for a runner and the claim of the poll fails
- **THEN** the skip counter does not change

#### Scenario: Count fails
- **WHEN** the count of the matching jobs fails and a matching job waits for a runner
- **THEN** the skip counter does not change, and the runner gets the job

### Requirement: Counter on the metrics route

The server SHALL list the skip counter on the metrics route.

#### Scenario: Fresh server
- **WHEN** an operator reads the metrics route after a start
- **THEN** the skip counter shows 0

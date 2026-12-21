# runner-poll-metrics Specification

## Purpose

A runner poll reads a bounded number of candidate jobs. This spec gives the counter that shows an operator how many matching jobs a poll left out.

## Requirements

### Requirement: Skip counter

When a runner poll skips a job at the bound of candidate jobs, the server SHALL add the number of skipped jobs to the skip counter.

#### Scenario: Queue over the bound
- **WHEN** a pool has 70 matching queued jobs and a runner polls
- **THEN** the skip counter increases by 6

#### Scenario: Queue under the bound
- **WHEN** a pool has 10 queued jobs and a runner polls
- **THEN** the skip counter does not change

#### Scenario: Queue over the count limit
- **WHEN** a pool has 2,000 matching queued jobs and a runner polls
- **THEN** the skip counter increases by 960, because a poll counts at most 1,024 matching jobs

### Requirement: Counter on the metrics route

The server SHALL list the skip counter on the metrics route.

#### Scenario: Fresh server
- **WHEN** an operator reads the metrics route after a start
- **THEN** the skip counter shows 0

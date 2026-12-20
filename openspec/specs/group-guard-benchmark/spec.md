# group-guard-benchmark Specification

## Purpose
The group guard benchmark measures what a change of the members of a group costs when the installation has many access limits. It covers the worst case, where the guard reads and parses every limit and lifts none, on each built-in store. It does not cover the gates and the approval rules that the guard also reads.

## Requirements

### Requirement: The cost of the group guard over many access limits has a benchmark

The store conformance package SHALL give a benchmark of the group guard of a group change over 10, 100 and 1000 access limits of the installation, in the worst case: each limit names another group, so the guard reads and parses every limit and lifts none. Each built-in store adapter SHALL run it.

#### Scenario: 1000 access limits on the SQLite store
- **WHEN** `go test -run '^$' -bench LimitGroups ./internal/store/sqlite` runs
- **THEN** it reports the time, the bytes and the allocations of one guard read for 10, 100 and 1000 limits

#### Scenario: PostgreSQL store without a test database
- **WHEN** `DUSTPAN_TEST_POSTGRES_URL` is not set
- **THEN** `BenchmarkLimitGroups` of the PostgreSQL store skips with the name of the variable

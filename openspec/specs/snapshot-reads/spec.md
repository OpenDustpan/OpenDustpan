# snapshot-reads Specification

## Purpose
This capability covers reads of the PostgreSQL store that must show one moment. A page of units and its labels come from one statement. A read of a past state that meets a conflict tells the caller to try again. It does not cover the shape or the filters of the page, or writes.

## Requirements

### Requirement: Single-statement unit page

When a caller reads one page of units on PostgreSQL, the server SHALL read the units and their labels in one statement, so that the page shows one snapshot.

#### Scenario: Unit with no labels
- **WHEN** the page holds a unit with no labels
- **THEN** the unit has an empty label map

#### Scenario: Unit with labels
- **WHEN** the page holds a unit with labels
- **THEN** the unit has each of its labels, also when a filter names only one of them

### Requirement: Mapped snapshot conflicts

When a read of a past state on PostgreSQL fails with SQLSTATE 40P01 or 40001, the store SHALL return `namespace.ErrUnavailable` with no driver text. The Pulumi Cloud-compatible API, for a past stack state, and the TFE-compatible API, for a past workspace state, SHALL answer this error with 503 and `Retry-After`.

#### Scenario: Conflict at begin
- **WHEN** the begin of the read of a past stack state or workspace state fails with 40P01 or 40001
- **THEN** the store returns `namespace.ErrUnavailable`

#### Scenario: Conflict at a read
- **WHEN** any statement after the begin fails with 40P01 or 40001, also the read of the first state for a time before it
- **THEN** the store returns `namespace.ErrUnavailable`

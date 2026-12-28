# job-token-claims Specification

## Purpose
A developer can see whether the server matched the job ref to a protected branch when the job started. Callers cannot set the flag, and a pinned revision never counts as a protected branch.

## Requirements

### Requirement: Job record fixes the protected flag

When the server starts a job, the server SHALL set in the job record whether the ref of the code location is a protected branch of the namespace, and SHALL NOT change the flag afterwards.

#### Scenario: Protected ref sets the flag
- **WHEN** a job starts through a Git host connection from a ref that equals a protected branch name of its namespace
- **THEN** the job record holds the flag true

#### Scenario: Other ref keeps the flag false
- **WHEN** a job starts from a ref that equals no protected branch name
- **THEN** the job record holds the flag false

#### Scenario: Later filter change does not change the flag
- **WHEN** the protected branches of the namespace change after the job started
- **THEN** the job record keeps the flag that it got at start

### Requirement: Exact match fails closed

The server SHALL treat a ref as protected only when it equals a protected branch name, with no pattern, no prefix and no cleaning.

#### Scenario: Glob and prefix do not match
- **WHEN** the protected branches hold `release/*` and a job starts from `release/1`
- **THEN** the job record holds the flag false

#### Scenario: Unreadable filter refuses the start
- **WHEN** the server cannot read the source filter of the namespace at start
- **THEN** the server creates no job and answers with an error that names the namespace

### Requirement: Pinned revision is never protected

The server SHALL set the flag false for a job whose code location names a revision, also when the ref equals a protected branch name, and SHALL NOT ask the source filter for it.

#### Scenario: Protected ref with a pinned revision keeps the flag false
- **WHEN** a job starts from a ref that equals a protected branch name and the location names a revision
- **THEN** the job record holds the flag false
- **THEN** the source filter is not asked

### Requirement: A caller cannot set the flag

The server SHALL set the flag itself, and SHALL refuse a start request that names it.

#### Scenario: Request with the flag is refused
- **WHEN** a start request holds the field refProtected
- **THEN** the server answers 400 and creates no job

### Requirement: Job answer shows the flag

The job answer of the REST API SHALL show the flag, the ref and the source of the start.

#### Scenario: Person reads the fact
- **WHEN** a person reads a job
- **THEN** the answer holds refProtected, the ref of the location and the source

### Requirement: A location with no connection is never protected

The server SHALL set the flag false for a job whose code location has no Git host connection, also when the ref equals a protected branch name, and SHALL NOT ask the source filter for it.

#### Scenario: Protected name with no connection keeps the flag false
- **WHEN** a job starts from a ref that equals a protected branch name and the location has no connection
- **THEN** the job record holds the flag false
- **THEN** the source filter is not asked

# state-write-gate Specification

## Purpose
The state-write gate decides if a principal may write the state of a unit. This capability covers how the server reads the deleted-unit facts for that decision on SQLite. It does not cover the gate rules or the facts of a unit that exists.

## Requirements

### Requirement: Snapshot deleted-unit facts

When the server reads deleted-unit facts for state.write on SQLite, the server SHALL read all rows inside one read-only transaction.

#### Scenario: Concurrent commit during fact read
- **WHEN** a commit lands while the server reads deleted-unit facts for state.write on SQLite
- **THEN** the gate uses facts from one snapshot and never mixes rows from before and after the commit.

#### Scenario: Failed read transaction
- **WHEN** the read-only transaction begin, select, or rollback fails or the context is canceled
- **THEN** the gate returns the store error, uses no partial facts, and refuses the write that needed the facts.

#### Scenario: Select and rollback both fail
- **WHEN** a select fails and the rollback also fails
- **THEN** the method closes the transaction and returns the select error.

### Requirement: Start without gate service

When the server starts with no gate service, the server SHALL write one WARN log line with the fixed message "state.write gates: off" and the attribute `reason`, as recordStateWriteGates does on main.

#### Scenario: Server starts with no gate service
- **WHEN** the server starts with no gate service configured
- **THEN** the log holds one WARN line "state.write gates: off" with its reason, and a server with a gate service logs the INFO line "state.write gates: on" and no WARN line.

#### Scenario: Repeat start with no gate service
- **WHEN** the process starts twice with no gate service
- **THEN** each start logs the line once and no start logs it twice.

#### Scenario: Log write failure at start
- **WHEN** the start-up log write fails
- **THEN** the server start continues on the current no-gate path.

### Requirement: Clean rollback path

Where the touched fact-read path rolls back, the server SHALL branch on the rollback error without the blank-assign pattern.

#### Scenario: Rollback then close
- **WHEN** rollback runs on the touched fact-read path and close then runs
- **THEN** the method closes the transaction and returns the first error with the close behavior unchanged.

### Requirement: Decision record retention setting

The server SHALL declare the installation setting `decisionRecords.retentionHours` in the settings resource. Its default SHALL be `0`, which keeps decision records forever. A value SHALL be `0` or a canonical whole number of hours from 24 to 87600. The server SHALL refuse every other value with a 400 answer that names the key, the value and the allowed range.

#### Scenario: Default keeps forever
- **WHEN** an administrator reads GET /api/dustpan/v1/settings on a new installation
- **THEN** the item `decisionRecords.retentionHours` has value `0` and source `default`

#### Scenario: Valid period is stored
- **WHEN** an administrator patches `decisionRecords.retentionHours` to the JSON number `8760` with the current revision
- **THEN** the item shows value `8760` and source `database`

#### Scenario: Hostile value is refused
- **WHEN** an administrator patches the key to `23`, `87601`, `-1`, `+24`, `024`, `1e3`, ` 24`, `24.0`, `abc` or an empty text
- **THEN** the server answers 400 and the stored value does not change

### Requirement: Shorter period needs a fresh authentication

When a change makes the retention period end records sooner than the period in force, including a change from `0` to a number of hours, the server SHALL require a fresh authentication, and SHALL treat a value that does not parse as such a change.

#### Scenario: Shorten without fresh step
- **WHEN** a caller with no fresh authentication changes `8760` to `720`
- **THEN** the server refuses the change and the stored value does not change

#### Scenario: Lengthen without fresh step
- **WHEN** a caller with no fresh authentication changes `720` to `8760`
- **THEN** the server stores the value

### Requirement: Change is recorded

When the value of the setting changes, the server SHALL write one audit entry in the transaction of the change. The setting SHALL NOT delete or change any audit entry.

#### Scenario: Audit entry of a change
- **WHEN** an administrator changes the value
- **THEN** the server writes one audit entry that names the key, the old value and the new value

#### Scenario: Refused stored value
- **WHEN** the database holds a value that the declaration refuses
- **THEN** the resource shows the default `0` and no record is deleted

### Requirement: A declare that skipped the gates keeps its lock

When the TFE-compatible state version create skips the unlocked-write gates because the caller holds the lock, the server SHALL declare the version only while the workspace still has that same lock (the same lock ID and holder). The service and the store SHALL each refuse the declare alone, and the server SHALL write a denied audit entry for the refusal.

#### Scenario: Force-unlock between the gate decision and the declare
- **WHEN** an operator force-unlocks the workspace after the handler skipped the gates and before the declare
- **THEN** the declare is refused with a lock error and no pending version exists.

#### Scenario: A new lock of the same principal
- **WHEN** the same principal, through another token or job or after a force-unlock, holds a new lock at the declare
- **THEN** the declare is refused with `ErrLockedByOther`.

#### Scenario: A lock of another principal
- **WHEN** another principal holds the lock at the declare
- **THEN** the declare is refused with `ErrLockedByOther`.

#### Scenario: The refusal is audited
- **WHEN** the domain or the store refuses such a declare for a lost lock
- **THEN** the audit log holds one denied entry with the action `unit:write-unlocked` and the reason "lock changed since the gate check".

### Requirement: A state write under a bound lock needs the token or the job that took it

When the lock of a workspace stores the access token or the job that took it, the server SHALL accept a state version create, a restore and a streamed state write of the holder subject only from that token or that job. Each other caller of the same subject SHALL get the lock conflict of its API, and the server SHALL write a denied `unit:write` audit entry. The handler and the workspace service SHALL each refuse the write alone.

#### Scenario: Another token of the same subject declares state
- **WHEN** token A of a person holds the lock and token B of the same person sends `POST /api/v2/workspaces/{id}/state-versions`
- **THEN** the answer is 409 with the code `workspace.locked` and the detail "is locked by User", no state version is declared, and the audit log holds a denied `unit:write` entry

#### Scenario: OpenTofu with another token of the same person
- **WHEN** token A holds the lock and OpenTofu with token B runs `tofu apply -lock=false`
- **THEN** OpenTofu fails with "Failed to save state" and "is locked by User", and the state does not change

#### Scenario: Another job of the same subject
- **WHEN** the job token of job A holds the lock and the job token of job B of the same subject declares state
- **THEN** the declare is refused with 409 and a denied `unit:write` entry

#### Scenario: A restore from another token
- **WHEN** token A holds the lock and token B of the same subject restores a state version
- **THEN** the answer is 409 with the code `workspace.locked` and no version is written

#### Scenario: A streamed write that names the lock of another token
- **WHEN** the lock that token A took through the TFE-compatible API holds the workspace and token B posts state to the HTTP backend with the ID of that lock
- **THEN** the answer is 423 with the lock info and no version is written

#### Scenario: A new lock after a force-unlock
- **WHEN** a principal with `unit:write-forced` force-unlocks the lock of token A and token B takes a new lock
- **THEN** token B declares state, and a declare of token A is refused with 409

### Requirement: A lock with no stored token keeps the subject rule

When the lock of a workspace stores no token and no job, the server SHALL apply the subject rule to a state write of the holder subject: the write meets the gates and the access limit of the token that writes.

#### Scenario: A lock that a session took
- **WHEN** a session or the bootstrap token took the lock and another token of the same subject declares state
- **THEN** the declare meets the gates and the access limit of that token, and no binding refusal applies

### Requirement: A job ends only a lock that names its job

When a job token sends an unlock or a force-unlock of a workspace whose lock does not name the job of the token, the server SHALL refuse the request with 403 and keep the lock, whoever holds the lock and whatever actions the grant of the job has. An ordinary TFE-compatible unlock SHALL name the job or the safe name of the holder from `job-token-names-no-person` and say that a person ends the lock. A force-unlock SHALL retain the refusal of the job token rule before the server looks up a holder for the answer. The server SHALL write a denied audit entry. The handler of each API and the workspace service SHALL each refuse the request alone.

#### Scenario: The lock of another person
- **WHEN** a person holds the lock of a workspace, and a job of another person in its apply phase with `unit:write-forced` sends a force-unlock through the TFE-compatible API or an `UNLOCK` through the HTTP backend
- **THEN** the answer is 403 with the refusal of the forced action, the lock stays, and the audit log holds one denied entry

#### Scenario: The lock of another job
- **WHEN** job A holds the lock and the job token of job B sends an unlock or a force-unlock
- **THEN** the answer is 403, the lock stays, and the audit log holds one denied entry

#### Scenario: A lock that names no job
- **WHEN** the lock names no job, and a principal with the credential of a job token names no job either
- **THEN** the answer of an unlock and of a force-unlock is 403, and the lock stays

#### Scenario: The own lock of the job
- **WHEN** job A holds the lock and the job token of job A sends an unlock
- **THEN** the workspace is not locked

#### Scenario: A person ends the lock of a job
- **WHEN** job A holds the lock and a person with `unit:write-forced` sends a force-unlock with an access token
- **THEN** the workspace is not locked, and the audit log holds an entry of the kind `change` with the action `unit:write-forced`

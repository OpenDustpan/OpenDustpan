# unmanaged-sweep-store Specification

## Purpose
The sweep store holds the state of unmanaged-job sweeps. This capability covers the fenced writes of the store and the check that a pool may run a sweep (a pool of the same namespace that is not a pool for jobs). It does not cover the sweep routes, the claimer or the runner credentials.

## Requirements

### Requirement: Fenced writes

If a write to the sweep store carries a fence that differs from the live fence of its namespace, then the server SHALL refuse the write with namespace.ErrFenced.

#### Scenario: Stale fence
- **WHEN** a write carries a stale failover version
- **THEN** the store returns namespace.ErrFenced and changes nothing

#### Scenario: Equal fence
- **WHEN** a write carries the live failover version
- **THEN** the store accepts the write

#### Scenario: Missing or deleted namespace
- **WHEN** a write names a namespace with no row or a soft-deleted namespace
- **THEN** the store refuses the write with namespace.ErrFenced and changes nothing

### Requirement: Atomic fence check

While a write runs, the server SHALL read the fence and change the rows in one transaction.

#### Scenario: Concurrent fence bump
- **WHEN** the failover version changes while a write is in flight
- **THEN** the store refuses the write with namespace.ErrFenced and no partial row stays

#### Scenario: Forced error
- **WHEN** a write fails after the fence check
- **THEN** the transaction rolls back and no row changes

### Requirement: Team sweep pool

If a sweep target names a pool without the sweep purpose or a pool of another namespace, then the server SHALL refuse the write.

#### Scenario: Jobs pool
- **WHEN** a target names a pool with the jobs purpose
- **THEN** the store refuses the write with a pool-purpose error

#### Scenario: Sweep pool of another namespace
- **WHEN** a target names a pool with the sweep purpose that belongs to another namespace
- **THEN** the store refuses the write with the same error as for an unknown pool

#### Scenario: Sweep pool of the team accepted
- **WHEN** a target names a pool with the sweep purpose that belongs to the namespace of the target
- **THEN** the store accepts the write

### Requirement: Pool checked at start

If the pool of a target is deleted, then the server SHALL refuse the start of a sweep.

#### Scenario: Deleted pool
- **WHEN** a sweep starts on a target whose pool is deleted
- **THEN** the store refuses the start and creates no sweep

#### Scenario: Changed purpose
- **WHEN** a sweep starts on a target whose stored pool ID names a pool without the sweep purpose, for example after a restore
- **THEN** the store refuses the start with a pool-purpose error

### Requirement: Finding bounds

If a call to Record holds more than 1,000 observations, then the server SHALL refuse the call. In this change the memory adapter enforces the limit. The SQL adapters meet it in the change 160-165-report-intake-findings (task 2.1), where they hold real findings.

#### Scenario: Oversize batch
- **WHEN** a caller sends 1,001 observations to Record
- **THEN** the store refuses the call and records nothing

### Requirement: Page bound

If a list call asks for more than 500 findings in one page, then the server SHALL refuse the call.

#### Scenario: Oversize page
- **WHEN** a caller asks for a page of 501 findings
- **THEN** the store refuses the call

### Requirement: One open sweep

If a sweep starts on a target that has a sweep not in a final status, then the server SHALL refuse the start with ErrScanBusy.

#### Scenario: Busy target
- **WHEN** a sweep starts on a target with a running sweep
- **THEN** the store refuses the second start with ErrScanBusy

#### Scenario: Concurrent starts
- **WHEN** two sweeps start at the same time on one target
- **THEN** exactly one start succeeds

#### Scenario: Ended sweep
- **WHEN** the last sweep of the target has the status succeeded, failed, canceled or expired
- **THEN** the store accepts a new start

### Requirement: Sweep transitions

If AdvanceScan receives an event that the transition table does not allow for the status, then the server SHALL refuse the call with ErrTransition.

#### Scenario: Illegal event
- **WHEN** a succeeded sweep receives the event of a start
- **THEN** the store returns ErrTransition and keeps the status

#### Scenario: Expiry
- **WHEN** a dispatched sweep receives the expire event
- **THEN** the sweep has the status expired

### Requirement: Finding action

If an action names a status that differs from the stored status of the finding, then the server SHALL refuse the action with ErrStatusChanged.

#### Scenario: Changed status
- **WHEN** a finding changed to ignored after a person read it as open
- **THEN** the store returns ErrStatusChanged and writes no audit entry

#### Scenario: Audit in one transaction
- **WHEN** an action succeeds
- **THEN** the status and the audit entry are stored together

### Requirement: Target delete

If a target has a sweep not in a final status, then the server SHALL cancel that sweep and delete the target in one transaction.

#### Scenario: Open sweep
- **WHEN** a caller deletes a target with a running sweep
- **THEN** the store cancels the sweep, deletes the target and writes the audit entry in the same transaction

#### Scenario: Duplicate name
- **WHEN** a caller creates a second target with the same name in a namespace
- **THEN** the store refuses the write with the exists error

### Requirement: Stable identity

While a row of the sweep store exists, the server SHALL key the row by the namespace ID and store a pool by its pool ID.

#### Scenario: Rename
- **WHEN** a namespace is renamed
- **THEN** the rows stay reachable by namespace ID

### Requirement: Backup coverage

When a backup runs, the server SHALL include the rows of the sweep tables.

#### Scenario: Round trip
- **WHEN** a backup and a restore run on a store with targets, sweeps, findings and rules
- **THEN** the restored store holds the same rows

### Requirement: A sweep matches its target by stable ID

The store SHALL give each sweep target a stable ID when it creates the target, and SHALL store that ID with each sweep of the target. The store SHALL match a sweep to its target by this ID, never by the name of the target.

#### Scenario: A target made again takes over no sweep
- **WHEN** a person deletes a target that has a sweep and creates a target with the same name
- **THEN** a start on the new target does not return ErrScanBusy and the sweeps of the new target do not list the sweep of the old target

#### Scenario: An update keeps the ID
- **WHEN** a person updates a target
- **THEN** the stable ID of the target does not change

#### Scenario: A caller cannot choose the ID
- **WHEN** a caller starts a sweep with a target ID that it chose
- **THEN** the store stores the ID of the live target of that name

#### Scenario: The delete cancels the sweeps of that target only
- **WHEN** a person deletes a target
- **THEN** the store cancels the sweeps that did not end and have the ID of that target

#### Scenario: A sweep stays as history
- **WHEN** a person deletes a target and no live target has its name
- **THEN** the sweeps of the deleted target stay and the list of the sweeps of that name returns them

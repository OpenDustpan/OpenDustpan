# manual-locks Specification

## Purpose
The manual locks capability covers the locks that a person puts on one unit, one collection or a whole namespace, with a reason that everyone sees. It states what a lock stops (new jobs, queued phases and the lock requests of a tool), what it lets finish (a phase that already runs), and who can remove it. The tool locks of OpenTofu and the update leases of the Pulumi CLI are in the capabilities of those tools, and a force-unlock of a tool never removes a manual lock.

## Requirements

### Requirement: A running job passes a manual lock after a rename
The server SHALL compare the stable unit ID and the namespace ID, not the unit
name, when a job token asks whether its phase started before a manual lock. A
rename of the unit SHALL NOT change the answer.

#### Scenario: Rename the unit of a running job
- **GIVEN** a running job with a live phase on unit `shop/prod` in namespace `shop`
- **WHEN** the unit is renamed to `shop/live` and a person takes a manual lock on `shop/live`
- **THEN** the lock request of the job passes, because its phase started before the lock

#### Scenario: Another unit with the same name
- **GIVEN** a running job on unit `shop/prod` with ID A
- **WHEN** a lock request names another unit with the name `shop/prod` and ID B
- **THEN** the phase clock answers `ErrNoPhase` and the request does not pass the lock

### Requirement: bulk-lock

When a caller sends 1 to 100 unit IDs and a reason to the bulk-lock route of a namespace, the server SHALL do the lock of each unit on its own, as a lock call on that unit alone does, and SHALL answer 200 with one result for each ID in the order of the request.

#### Scenario: Mixed result
- **WHEN** one of the units already has a manual lock and the others have none
- **THEN** the answer is 200 with one result for each ID, the result of the locked unit has the error lock.already-locked, the other units are locked with the holder and the reason of the call, and each locked unit has one audit entry

#### Scenario: Too many units
- **WHEN** a call names 101 units, or no unit
- **THEN** the server answers 400 with the error code lock.bulk-size and changes nothing

#### Scenario: A unit that the caller cannot lock
- **WHEN** the caller has unit:read and no unit:lock on one of the units
- **THEN** the result of that unit has the 403 error of a lock call on that unit alone, the server writes a denied audit entry for it, and the other units are locked

#### Scenario: A unit that is not visible
- **WHEN** an ID names a unit that does not exist, a unit in another namespace, or a unit that the caller cannot read
- **THEN** the three results are equal: 404 with the error code lock.target-not-found

#### Scenario: Retry with the same key
- **WHEN** the caller sends the call again with the same Idempotency-Key and the same body
- **THEN** each unit that the first call locked answers its stored result and is not locked a second time, and each unit that failed with 5xx or 429 is done again

### Requirement: bulk-unlock

When a caller sends 1 to 100 unit IDs to the bulk-unlock route of a namespace, the server SHALL remove the lock of each unit that the caller holds, as an unlock call on that unit alone does, and SHALL answer 200 with one result for each ID in the order of the request.

#### Scenario: Lock of another holder
- **WHEN** another person holds the lock of one of the units
- **THEN** the result of that unit has the error lock.not-holder and the lock stays, and the locks that the caller holds are removed

#### Scenario: Unit with no lock
- **WHEN** a unit has no manual lock
- **THEN** the result of that unit has the error lock.not-locked and the other units keep their results

#### Scenario: Repeated ID
- **WHEN** one ID is in the call two times and the caller holds the lock
- **THEN** the first result is ok and the second result has the error lock.not-locked

### Requirement: The OpenTofu lock request meets a manual lock in the transaction of the save

The store SHALL refuse a write that takes a new tool lock on a workspace while a manual lock covers the workspace, on the workspace, on its collection or on its namespace, in the transaction of the write. The refusal SHALL match `workspace.ErrLocked` and `manuallock.ErrLocked`. A job phase that started before the manual lock SHALL pass it. A write under a tool lock that the workspace held before SHALL pass.

#### Scenario: a manual lock that commits after the check of the service
- **WHEN** a manual lock covers the workspace and a write takes a new tool lock with no phase that started before it
- **THEN** the store refuses the write and the workspace holds no tool lock

#### Scenario: a phase that started before the manual lock
- **WHEN** the phase of the job of the request started before the manual lock
- **THEN** the write takes the tool lock

#### Scenario: a pass that the caller sets
- **WHEN** a caller puts a phase start in the context of a lock request
- **THEN** the service replaces it with the phase of the job of the request, or with no pass

### Requirement: An unlocked OpenTofu state write meets a manual lock in the transaction of the write

The store SHALL refuse the declare and the finalize of a state write that holds no tool lock while a manual lock covers the workspace, on the workspace, on its collection or on its namespace, each in its own transaction. The refusal SHALL match `workspace.ErrLocked` and `manuallock.ErrLocked`. No job phase SHALL pass it, because the write holds no tool lock. The store SHALL also refuse the write when it cannot read the locks and when the inventory does not hold the workspace. The API SHALL write a denied audit entry with the action `unit:write-unlocked` for the refusal, and the entry SHALL NOT hold the reason text of the lock. The answer to a refused upload SHALL have the code `state-version.upload-locked` and a fixed text, without the holder, the object and the reason of the lock, because the upload URL gives no permission to read the lock. The answer to a refused declare SHALL name them, because the caller signed in and may write the workspace.

#### Scenario: a manual lock between the declare and the finalize
- **WHEN** a manual lock covers the workspace after the declare of an unlocked write
- **THEN** the store refuses the finalize and the current state of the workspace does not change

#### Scenario: the answer to an upload under a manual lock
- **WHEN** a manual lock of alice with the reason "release freeze" stops an upload
- **THEN** the server answers 409 with `state-version.upload-locked`, and the answer holds neither "alice" nor "release freeze"

#### Scenario: a declare under a manual lock
- **WHEN** a manual lock covers the workspace and a request declares an unlocked write
- **THEN** the store refuses the declare and keeps no version

### Requirement: The start of a Pulumi update meets a manual lock in the transaction of the start

The store SHALL refuse the start of a mutating update of a stack while a manual lock covers the stack, on the stack, on its collection or on its namespace, in the transaction of the start. The refusal SHALL match `stack.ErrUpdateConflict` and `manuallock.ErrLocked` and SHALL change nothing. A job phase that started before the manual lock SHALL pass it. The start of a preview or of a dry run, and the save of an update that already runs, SHALL pass.

#### Scenario: a manual lock that commits after the check of the service
- **WHEN** a manual lock covers the stack and a mutating update starts with no phase that started before the lock
- **THEN** the store refuses the start, the update stays not started and the stack has no running update

#### Scenario: a phase that started before the manual lock
- **WHEN** the phase of the job of the request started before the manual lock
- **THEN** the update starts

#### Scenario: a pass that the caller sets
- **WHEN** a caller puts a phase start in the context of the start of an update
- **THEN** the service replaces it with the phase of the job of the request, or with no pass

#### Scenario: the manual locks cannot be read
- **WHEN** the read of the manual locks fails in the transaction of the start
- **THEN** the store refuses the start with the error of the read

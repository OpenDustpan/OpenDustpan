## ADDED Requirements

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

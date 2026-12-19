## ADDED Requirements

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

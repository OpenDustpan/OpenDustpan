## ADDED Requirements

### Requirement: A gate save names the held tool locks

The save of a gate at `state.write` SHALL read the tool locks held on the units of its scope. Without `acceptHeldLocks`, a held lock SHALL answer 409 `gate.held-locks`, list each lock with its unit, holder and time, and store nothing. With it, the save SHALL go on and its audit entry SHALL name each lock. A read error SHALL answer 503.

#### Scenario: A lock is held
- **WHEN** a client holds the lock of a workspace and an administrator saves a gate at `state.write` of its namespace
- **THEN** the server answers 409 with the code `gate.held-locks` and the lock of the workspace in `heldLocks`, and stores nothing

#### Scenario: The save accepts the held locks
- **WHEN** the administrator repeats the save with `"acceptHeldLocks": true`
- **THEN** the server stores the gate and the audit entry of the save names the held lock

#### Scenario: A gate at another decision point
- **WHEN** an administrator saves a gate at `change.planned` while a lock is held
- **THEN** the server stores the gate with no flag

#### Scenario: The locks cannot be read
- **WHEN** the read of the held locks fails
- **THEN** the server answers 503 with the code `gate.unavailable` and stores nothing

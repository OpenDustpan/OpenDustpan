## ADDED Requirements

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

## ADDED Requirements

### Requirement: Lock entry of a namespace

When the switch is locked, the server SHALL write one audit entry `ip-allowlist.lock-applied` with the state `off` or `on` in the audit scope of each namespace. It SHALL write a new entry only when the lock state differs from the newest such entry.

#### Scenario: Lock off, namespace entry
- **WHEN** the server starts with the switch locked off and a namespace has no earlier lock entry
- **THEN** the audit scope of the namespace gets one entry `ip-allowlist.lock-applied` with the state `off`, and the settings of the namespace show the switch as locked

#### Scenario: Lock off, second start
- **WHEN** the server starts again with the same lock
- **THEN** the audit scope of each namespace gets no second entry

#### Scenario: Lock changes
- **WHEN** the lock changes from off to on and then to off
- **THEN** the audit scope of each namespace gets one entry for each change

#### Scenario: Lock on, no earlier entry
- **WHEN** the server starts with the switch locked on and a namespace has no earlier lock entry
- **THEN** the audit scope of the namespace gets no entry

#### Scenario: Namespace made under the lock
- **WHEN** a person makes a namespace while the switch is locked off
- **THEN** the audit scope of the namespace gets the entry right after the creation, and the next start writes it if that write failed

#### Scenario: Entry write fails after the create
- **WHEN** the write of the entry fails after a successful create
- **THEN** the create stays, the server logs and audits the error, and the access decision does not change

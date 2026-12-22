## ADDED Requirements

### Requirement: Simulate drafts over records

When a caller with action namespace:simulate-gates on the namespace posts draft gates and draft approval rules with a record filter, the server SHALL give for each readable stored record the stored result and the new result.

#### Scenario: Draft gates and approval rules change one past refusal
- **WHEN** a caller with action namespace:simulate-gates on the namespace posts draft gates and draft approval rules with a decision point and a time range that matches stored records
- **THEN** the answer holds one row per replayed record with the stored result next to the new result, including the changed refusal.

### Requirement: Draft in place of a live gate

When a draft has the ID of a live gate of the same scope, the server SHALL use the draft in place of the live gate, and the answer SHALL list each replaced gate. Each other live gate stays in the simulation.

#### Scenario: Draft of a live gate
- **WHEN** a draft has the ID of a live gate
- **THEN** the new result reads the draft and not the live gate, and the answer names the replaced gate and its version

### Requirement: Who may simulate

Of the built-in roles, only the namespace administrator SHALL hold namespace:simulate-gates.

#### Scenario: Caller that only reads gates
- **WHEN** a caller holds namespace:read-gates and not namespace:simulate-gates
- **THEN** the server refuses the simulation and evaluates nothing

### Requirement: Stable IDs in the record

A decision record SHALL store the stable IDs of the principal, of its groups and of the unit, so that a later simulation gives the engine the same request. It SHALL store no name for them beyond the names that it holds already.

#### Scenario: Renamed group
- **WHEN** a group of the subject gets a new name after the record
- **THEN** a simulation of a draft that names the group ID gives the same match as before the rename

#### Scenario: Record from before the IDs
- **WHEN** a record has no stable IDs
- **THEN** the server skips it like a record with a schema that it cannot read

### Requirement: No side effects

When a caller posts drafts to the simulate route, the server SHALL store nothing and change no change.

#### Scenario: Replay stores nothing
- **WHEN** a caller posts drafts to the simulate route
- **THEN** no gate, approval, job, or change order changes and no record is stored.

#### Scenario: Draft with write side effect
- **WHEN** a draft gate tries a store write during replay
- **THEN** the replay stores nothing and changes no change.

### Requirement: Replay filter and snapshot

When the server replays stored records, the server SHALL use one snapshot of the drafts with a timeout and skip each unreadable or schema-unknown record with no trace of it in the answer.

#### Scenario: One change not readable
- **WHEN** a stored record names a change the caller cannot read with the read action of that change
- **THEN** the answer holds no row, no ID, no fact content and no count for that record.

#### Scenario: Schema version not readable
- **WHEN** a stored record holds a fact schema version the engine cannot read
- **THEN** the answer holds no row, no ID and no count for that record.

#### Scenario: Concurrent draft edit during replay
- **WHEN** drafts change while a replay runs
- **THEN** the answer reflects the snapshot at request start only.

#### Scenario: Replay exceeds its time
- **WHEN** a replay passes its timeout or the caller cancels it
- **THEN** the server stops the replay, stores nothing, and answers 504.

### Requirement: Bounded replay

When the time range matches more than 1,000 stored records before the readability check, the server SHALL refuse the request and evaluate nothing.

#### Scenario: Range matches more than 1,000 records
- **WHEN** the time range matches more than 1,000 stored records before the readability check
- **THEN** the server refuses with 422 and evaluates nothing.

### Requirement: Invalid simulate input

When the simulate request holds an unknown decision point, a bad time range, invalid draft syntax, or no draft, the server SHALL refuse the request and evaluate nothing.

#### Scenario: Unknown decision point or bad time range
- **WHEN** the filter names an unknown decision point or a start time after its end time
- **THEN** the server refuses with 422 and evaluates nothing.

#### Scenario: Invalid draft syntax or empty drafts
- **WHEN** a draft gate or draft approval rule has invalid syntax or the request holds no draft
- **THEN** the server refuses with 422 and evaluates nothing.

### Requirement: Empty result and fact integrity

When the server replays stored records, the server SHALL skip each record with a fact hash mismatch with no trace and replay draft approval rules against the stored signatures.

#### Scenario: No records matched
- **WHEN** the filter matches zero stored records
- **THEN** the answer holds zero rows and stores nothing.

#### Scenario: Fact document hash mismatch
- **WHEN** a stored fact document does not match its SHA-256
- **THEN** the answer holds no row, no ID and no count for that record.

#### Scenario: Draft approval replay
- **WHEN** the request holds draft approval rules
- **THEN** the new result reflects the draft approval rules against the stored signatures and eligible approvers.

### Requirement: Starter pack list and install

When a caller with action namespace:manage-gates on the namespace installs a starter pack, the server SHALL make the gate of the pack in evaluate mode only, in one write.

#### Scenario: List starter packs
- **WHEN** a caller with action namespace:read-gates on the namespace lists starter packs
- **THEN** the answer lists each shipped pack with its ID, version, and designed-against framework.

#### Scenario: Install starter pack
- **WHEN** a caller with action namespace:manage-gates on the namespace installs a starter pack and the namespace has no gate with the ID of its gate
- **THEN** the made gate has mode evaluate, and one audit entry names the caller, the gate, the pack ID and the pack version.

#### Scenario: Pack asks for enforce
- **WHEN** any gate of the pack asks for a mode other than evaluate
- **THEN** the server refuses the whole install and makes no gate.

#### Scenario: Gate ID already exists
- **WHEN** a pack gate uses a gate ID that the namespace already holds
- **THEN** the server refuses the whole install with 409 and makes no gate.

#### Scenario: Same pack version installed again
- **WHEN** the caller installs a pack whose gate the namespace still holds
- **THEN** the server refuses with 409 and makes no change.

#### Scenario: Later version of a pack
- **WHEN** the namespace holds the gate of version 1 of a pack, and the caller installs version 2
- **THEN** the server refuses with 409 and keeps the gate with its edits and its mode.

#### Scenario: Install after a delete
- **WHEN** a person deleted the gate of the pack and installs the pack again
- **THEN** the server makes the gate again.

#### Scenario: Fresh sign-in
- **WHEN** a caller with an old sign-in installs a pack
- **THEN** the server does not ask for a fresh sign-in, because an install only adds gates in evaluate mode
- **AND** the later switch of a gate to enforce asks for it as for any gate

#### Scenario: Two installs at the same time
- **WHEN** two callers install the same pack at the same time
- **THEN** one install makes the gates and the other is refused with no duplicate gate.

#### Scenario: Unknown pack ID
- **WHEN** the caller installs a pack ID the server does not ship
- **THEN** the server answers 404 and makes no change.

### Requirement: Pack wording

Where a starter pack names a control framework, the server SHALL ship text that says designed against that framework and never claims compliance.

#### Scenario: Pack text check
- **WHEN** CI checks the text of each shipped starter pack
- **THEN** the text says designed against the named framework and says nothing that claims compliance.

#### Scenario: Hostile pack at runtime
- **WHEN** a pack names a mode other than evaluate or text that claims compliance
- **THEN** the server refuses the load.

### Requirement: Pack gate test files

Where a starter pack ships a gate, the server SHALL ship a test file for that gate that gate.RunTestFile runs in CI.

#### Scenario: Gate without test file
- **WHEN** a pack gate has no test file that gate.RunTestFile runs
- **THEN** the server refuses the pack load and CI fails.

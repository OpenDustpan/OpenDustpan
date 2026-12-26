## ADDED Requirements

### Requirement: Say whether the input keys are known

When the server evaluates a change, the server SHALL set `change.available` to false and each key set to empty if it does not know the input keys of the change.

#### Scenario: No source of the keys
- **WHEN** a change is evaluated and the server has no producer of the input keys
- **THEN** the record holds `change.available` false and empty key sets

#### Scenario: Failed producer
- **WHEN** the producer of the input keys writes a part of the keys and fails
- **THEN** the record holds no part of the keys, and the decision has a warning that hides the cause

### Requirement: Evaluate a change with unknown input keys

When the server does not know the input keys of a change, the server SHALL evaluate the gates of the change.

#### Scenario: No gate reads the keys
- **WHEN** a change has unknown input keys and no gate matches
- **THEN** the change is allowed

#### Scenario: Gate that denies unknown keys
- **WHEN** an enforcing gate denies on `!context.change.available || context.change.inputKeys.contains("cidr")` and the keys are unknown
- **THEN** the change is denied

### Requirement: Refuse a condition that does not read the flag

If a clause reads a field of the group `change` or of the group `paths` and does not read the flag `available` of that group, then the server SHALL refuse the save.

#### Scenario: Keys with no flag
- **WHEN** a caller saves a gate whose condition is `context.change.inputKeys.contains("cidr")`
- **THEN** the save is refused with `gate.ErrInvalid`

#### Scenario: Flag of another group
- **WHEN** a caller saves a gate that reads `context.paths.changed` and only `context.change.available`
- **THEN** the save is refused with `gate.ErrInvalid`

### Requirement: Refuse the whole context

If a condition of a gate, the `unless` of a gate or an access limit uses `context` in another form than `context` with the name of a fact or a group, then the server SHALL refuse the save.

#### Scenario: Context in a record
- **WHEN** a caller saves a gate whose condition is `{"a": context}.a.change.inputKeys.contains("cidr")`
- **THEN** the save is refused with `gate.ErrInvalid`

#### Scenario: Context in an access limit
- **WHEN** a caller saves an access limit whose clause reads `{"a": context}.a.principal.credential`
- **THEN** the save is refused with `gate.ErrInvalid`

### Requirement: Hold the changed paths in the group paths

The server SHALL give the changed paths of a change in `paths.changed`, and `paths.available` SHALL say whether the server knows them.

#### Scenario: Large list
- **WHEN** the fact document is above its limit and `paths.changed` is the largest set
- **THEN** the server empties `paths.changed`, names it in `document.truncated`, and keeps `paths.touches` and `paths.only`

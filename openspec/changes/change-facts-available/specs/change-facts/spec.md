## ADDED Requirements

### Requirement: Say whether the input keys are known

When the server evaluates a change, the server SHALL set `change.available` to false and each key set to empty if it does not know the input keys of the change. The server SHALL keep `change.available` and `paths.available` false until a producer fills the facts.

#### Scenario: No source of the keys
- **WHEN** a change is evaluated and the server has no producer of the input keys
- **THEN** the record holds `change.available` false, `paths.available` false, and empty key and path sets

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

#### Scenario: Gate on a list that the server emptied
- **WHEN** an enforcing gate denies on `!context.change.available || context.document.truncated.contains("change.inputKeys") || context.change.inputKeys.contains("cidr")` and the server emptied the keys to fit the document
- **THEN** the change is denied

### Requirement: Require the flag on the branch that evaluates a read

If a clause reads a field of a group with an `available` flag, the server SHALL refuse the save unless that group's flag guards the read on every branch that evaluates it, including negation, `if`, `&&` and `||`. The server SHALL refuse the save when an unavailable value could make a negative membership condition pass.

#### Scenario: Keys with no flag
- **WHEN** a caller saves a gate whose condition is `context.change.inputKeys.contains("cidr")`
- **THEN** the save is refused with `gate.ErrInvalid`

#### Scenario: Negative membership with no flag
- **WHEN** a caller saves a gate whose condition is `!context.change.inputKeys.contains("cidr")`
- **THEN** the save is refused with `gate.ErrInvalid`

#### Scenario: Flag in another branch
- **WHEN** a caller saves a gate whose condition is `context.change.available || !context.change.inputKeys.contains("cidr")`
- **THEN** the save is refused with `gate.ErrInvalid`

#### Scenario: Flag in another clause
- **WHEN** a caller saves a gate whose `condition` is `context.change.available` and whose `unless` is `context.change.inputKeys.contains("cidr")`
- **THEN** the save is refused with `gate.ErrInvalid`

#### Scenario: Flag of another group
- **WHEN** a caller saves a gate that reads `context.paths.changed` and only `context.change.available`
- **THEN** the save is refused with `gate.ErrInvalid`

#### Scenario: Guarded negative membership
- **WHEN** a caller saves a gate whose condition is `context.change.available && !context.change.inputKeys.contains("cidr")`
- **THEN** the save accepts the gate and unknown keys do not match it

### Requirement: Refuse the whole context

If a condition of a gate, the `unless` of a gate or an access limit uses `context` in another form than `context` with the name of a fact or a group, including inside a negation or a short-circuit branch, then the server SHALL refuse the save. If a clause hides a group behind another name before reading its field, the server SHALL refuse the save unless the flag guards that read.

#### Scenario: Context in a record
- **WHEN** a caller saves a gate whose condition is `{"a": context}.a.change.inputKeys.contains("cidr")`
- **THEN** the save is refused with `gate.ErrInvalid`

#### Scenario: Context in a negation or short-circuit branch
- **WHEN** a caller saves a gate whose condition is `true || ({"a": context}.a.paths.changed.contains("main.tf"))`
- **THEN** the save is refused with `gate.ErrInvalid`

#### Scenario: Context in an access limit
- **WHEN** a caller saves an access limit whose clause reads `{"a": context}.a.principal.credential`
- **THEN** the save is refused with `gate.ErrInvalid`

#### Scenario: Group hidden behind another name
- **WHEN** a caller saves a gate whose condition is `{"c": context.change}.c.inputKeys.contains("cidr")`
- **THEN** the save is refused with `gate.ErrInvalid`

### Requirement: Validate stored rules before use

The server SHALL check each stored gate against the fact schema version 1.1 with the rules of the save before the gate decides. A gate that does not pass SHALL count as a gate in error. Embedders SHALL validate stored rules with the new schema before an upgrade.

#### Scenario: Stored gate from schema 1.0
- **WHEN** the server evaluates a stored gate whose condition reads `context.change.paths` or reads the keys without a guard on the evaluated branch
- **THEN** the gate counts as a gate in error and does not match

### Requirement: Hold the changed paths in the group paths

The server SHALL give the changed paths of a change in `paths.changed`, and `paths.available` SHALL say whether the server knows them.

#### Scenario: Large list
- **WHEN** the fact document is above its limit and `paths.changed` is the largest set
- **THEN** the server empties `paths.changed`, names it in `document.truncated`, and keeps `paths.touches` and `paths.only`

## ADDED Requirements

### Requirement: Per-unit trigger cap

When a save adds a trigger above 20 triggers on one unit, the server SHALL refuse the save with error code trigger.invalid.

#### Scenario: Save with 20 triggers
- **WHEN** a save adds a 21st trigger to a unit
- **THEN** the server answers 422 with error code trigger.invalid and the cap number 20

#### Scenario: PUT without new row
- **WHEN** a PUT keeps the same unit and the same source
- **THEN** the save succeeds without counting a new trigger

### Requirement: Per-source follower cap

When a save adds a follower above 50 followers of one source, the server SHALL refuse the save with error code trigger.invalid.

#### Scenario: Save with 50 followers
- **WHEN** a save adds a 51st follower to one source
- **THEN** the server answers 422 with error code trigger.invalid and the cap number 50

#### Scenario: PUT changes source
- **WHEN** a PUT moves a trigger to a new source
- **THEN** the server counts one follower on the new source and drops one from the old source

### Requirement: Caps read at each save

When an administrator changes a cap, the server SHALL use the new value at the next save.

#### Scenario: Raised cap
- **WHEN** an administrator raises a cap
- **THEN** the next save with the same counts succeeds

#### Scenario: Lowered cap keeps rows
- **WHEN** an administrator lowers a cap below the current count
- **THEN** existing triggers stay and only a save that adds above the new cap is refused

### Requirement: Serialized namespace writes

While two trigger saves of one namespace run at the same time, the server SHALL serialize the writes.

#### Scenario: Concurrent closing saves
- **WHEN** two saves of one namespace that together close a loop run at the same time
- **THEN** one save succeeds and the other answers 409 with error code trigger.cycle and the loop path

### Requirement: Cycle refused at save

When a trigger save makes a follows cycle, the server SHALL refuse the save with error code trigger.cycle.

#### Scenario: Closing save
- **WHEN** a save closes a follows loop
- **THEN** the server answers 409 with error code trigger.cycle and names the units of the loop in order

#### Scenario: Disabled trigger skipped
- **WHEN** the only closing edge belongs to a disabled trigger
- **THEN** the save succeeds

### Requirement: Deep chain stops

Before the dispatcher starts the followers of a source, it SHALL walk the chain of enabled follows triggers above the source in the stored rows. The depth of a follower is the number of follows triggers on the longest path that ends at it. The walk SHALL go level by level and visit each unit at most once in a level, so many triggers on each unit do not multiply its cost. A unit in level 11 means a cycle or a depth above 10. The server SHALL refuse the start of a follower when the path to it has a cycle or its depth is above 10. A save cannot store such a cycle, but a row of another version or of a restored backup can.

#### Scenario: Depth above 10
- **WHEN** the depth of a follower is 11
- **THEN** the dispatcher refuses the start, writes one audit entry and one log line, and names the depth and the limit

#### Scenario: Stored cycle
- **WHEN** a path above the follower holds a cycle, with or without the source in it
- **THEN** the dispatcher refuses the start, writes one audit entry and one log line, and names the units of the cycle in order

#### Scenario: Two sources of one unit
- **WHEN** a unit on the path follows two sources, one at depth 2 and one at depth 9
- **THEN** the depth of the unit is 10

#### Scenario: Chain that cannot be read
- **WHEN** the read of the chain fails
- **THEN** the dispatcher starts nothing

#### Scenario: Manual fire
- **WHEN** a person fires a trigger by hand inside such a chain
- **THEN** the start goes on, because one person starts one plan

### Requirement: Depth refusal fail-closed

If the audit write for a refused trigger start fails, then the server SHALL keep the start refused.

#### Scenario: Audit write fails
- **WHEN** the audit write for a refused start fails
- **THEN** the start stays refused and the log line is still written

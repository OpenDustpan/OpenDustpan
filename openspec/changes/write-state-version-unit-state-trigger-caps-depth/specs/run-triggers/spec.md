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

### Requirement: Job origin depth

The dispatcher SHALL record the verified parent depth plus one in each automatic follows job origin. A verified missing origin counts as zero. The dispatcher SHALL refuse a proposed job depth above 10 independently of the stored graph.

#### Scenario: First automatic start
- **WHEN** an authorized start has a verified root without an origin and a safe graph
- **THEN** the plan job records depth 1

#### Scenario: Last allowed start
- **WHEN** the parent depth is 9 and the longest stored path including the new edge has length 10 with no cycle
- **THEN** an otherwise valid start records depth 10

#### Scenario: Shortened graph
- **WHEN** the parent depth is 10 and only one enabled edge remains
- **THEN** the dispatcher refuses depth 11 before starting a job

#### Scenario: Untrusted parent
- **WHEN** the expected parent cannot be read, has invalid depth or belongs to a different source or namespace
- **THEN** the dispatcher refuses the start without recording success

### Requirement: Deep chain stops

Before an automatic start, the dispatcher SHALL refuse a cycle or a longest enabled follows path above 10 edges in the stored graph, including the proposed edge. It SHALL walk predecessors level by level and visit each unit at most once per level. Reaching level 11 proves the bound was exceeded but does not by itself prove a cycle.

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
- **WHEN** an authorized person fires a trigger by hand inside such a chain
- **THEN** one plan starts at depth zero with the caller and trigger ID, without walking the chain

### Requirement: Depth refusal fail-closed

For each automatic attempt refused by one or both depth checks, the dispatcher SHALL write exactly one target-scoped denial audit entry and one log line. The refusal SHALL name a proven loop in order or give the depth and limit for an exceeded bound. Only authorized readers may see path identities. The dispatcher SHALL keep the start refused if the audit write fails.

#### Scenario: Both checks refuse
- **WHEN** the proposed job depth exceeds 10 and the stored graph contains a proven loop
- **THEN** one refusal names the loop for authorized readers, with one audit entry, one log line and no job

#### Scenario: Audit write fails
- **WHEN** the audit write for a refused start fails
- **THEN** the start stays refused and the log line is still written

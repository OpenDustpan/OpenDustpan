## ADDED Requirements

### Requirement: A limit names a principal and a group by stable ID

The server SHALL send the stable ID of the principal record and the stable IDs of its active groups to the policy engine when it checks an access limit or a gate. A policy text SHALL name a principal and a group by these IDs. The subject of a principal and the name of a group are labels and SHALL NOT match a policy.

#### Scenario: A principal made again does not meet the limit of the old principal
- **WHEN** an administrator deletes a principal that a limit names by ID, and someone makes a principal with the same subject
- **THEN** the limit does not hold for the new principal

#### Scenario: A limit that names the subject names no one
- **WHEN** a limit names a principal by its subject
- **THEN** the limit holds for no principal

#### Scenario: A rename of a group lifts no limit
- **WHEN** an administrator renames a group that a limit names by ID
- **THEN** the group guard allows the rename on the grants check alone

### Requirement: The save refuses a group that does not exist

If the text of an access limit names a group ID that no group has, then the server SHALL refuse the save with the status 422 and the code gate.invalid.

#### Scenario: Unknown group ID
- **WHEN** a caller saves a limit that names a group ID that no group has
- **THEN** the server answers 422 with the code gate.invalid and stores nothing

#### Scenario: A name in place of an ID
- **WHEN** a caller saves a limit that names a group by its name
- **THEN** the server answers 422 with the code gate.invalid and stores nothing

### Requirement: The save refuses a principal that does not exist

If the text of an access limit names a principal ID that no principal has, then the server SHALL refuse the save with the status 422 and the code gate.invalid.

#### Scenario: Unknown principal ID
- **WHEN** a caller saves a limit that names a principal ID that no principal has
- **THEN** the server answers 422 with the code gate.invalid and stores nothing

#### Scenario: A subject in place of an ID
- **WHEN** a caller saves a limit that names a principal by its subject
- **THEN** the server answers 422 with the code gate.invalid and stores nothing

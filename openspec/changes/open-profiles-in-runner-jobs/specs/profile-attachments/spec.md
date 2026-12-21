## ADDED Requirements

### Requirement: A profile attaches to a namespace, a collection or a unit
The server SHALL keep profile attachments that name the profile, the object and the authority by stable ID.

#### Scenario: Attach to a unit
- **WHEN** a caller with `profile:attach` and `profile:open` on the profile and `unit:manage` on the unit attaches the profile
- **THEN** the server answers 201 with the attachment, its ETag and the caller as the authority
- **AND** the server writes one audit entry in the transaction of the write

#### Scenario: Rename of the unit or the profile
- **WHEN** a person renames the unit or the profile
- **THEN** the attachment still names both

#### Scenario: Unit made again with the same name
- **WHEN** a unit is purged and a new unit gets its name
- **THEN** the new unit has no attachment of the old unit

### Requirement: An attach needs each action of the caller
The server SHALL refuse an attach or a re-authorize when the caller lacks `profile:attach` or `profile:open` on the profile, `profile:open` on a profile that it imports or reads, or `unit:manage` on the object. The refusal MUST write an audit entry with the outcome denied.

#### Scenario: No open on an imported profile
- **WHEN** the caller may open the profile but not a profile that it imports
- **THEN** the server answers 403 and names the action
- **AND** no attachment exists

### Requirement: The merge order of attachments is explicit
The server SHALL order the attachments of a unit as the namespace, then its collection, then the unit, each by position. Two attachments of one object MUST NOT share a position or a profile.

#### Scenario: Same position
- **WHEN** a caller attaches a second profile at a position that is in use on the object
- **THEN** the server answers 409 and names the attachment that holds the position

### Requirement: An attached profile stays
The server SHALL refuse the delete of a profile that an attachment names.

#### Scenario: Delete of an attached profile
- **WHEN** a person deletes a profile that a unit attaches
- **THEN** the server answers 409 `profile.in-use` and names the object

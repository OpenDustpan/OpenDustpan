## ADDED Requirements

### Requirement: Override forbidden

If a wider level forbids overrides, then the server SHALL refuse a narrower value that differs from it with status 409 that names that level.

#### Scenario: Namespace forbids
- **WHEN** a unit sets pre-merge while the namespace forbids overrides
- **THEN** the write is refused with 409 and names the namespace setting

#### Scenario: Collection forbids
- **WHEN** the namespace allows overrides, the collection forbids them and a unit sets a different value
- **THEN** the write is refused with 409 and names the collection setting

### Requirement: Order of the levels

The server SHALL resolve the apply timing of a unit in this order: the namespace value when the namespace forbids overrides, then the collection value when the collection forbids overrides, then the unit value, then the collection value, then the namespace value, then post-merge. The answer SHALL name the level that gives the value.

#### Scenario: Both levels forbid
- **WHEN** the namespace forbids overrides with post-merge and the collection holds a forbid with pre-merge from an earlier write
- **THEN** the effective value is post-merge and names the namespace level

#### Scenario: Only the collection forbids
- **WHEN** the namespace sets pre-merge and allows overrides, and the collection forbids overrides with post-merge
- **THEN** the effective value of each unit in the collection is post-merge and names the collection level

### Requirement: Collection default

The server SHALL keep one apply timing and one override flag for each collection by the stable ID of the collection, with a version. A write SHALL name the version that the caller read. The answer SHALL show the stored value and the effective value of a unit that sets none.

#### Scenario: Read with no value
- **WHEN** a person reads the defaults of a collection that never set them
- **THEN** the answer has version 0, no stored value, and the effective value with its level

#### Scenario: Collection made again
- **WHEN** a person deletes a collection with a default and makes one with the same name
- **THEN** the new collection has no default and the audit entry of the delete names the removed values

#### Scenario: Namespace forbids a collection value
- **WHEN** the namespace forbids overrides with post-merge and a person sets pre-merge on a collection
- **THEN** the write is refused with 409 and names the namespace setting

### Requirement: Move between collections

When a unit moves to another collection, the server SHALL resolve its apply timing from the new collection at the next read and SHALL NOT change the stored value or the version of the settings of the unit.

#### Scenario: Move into a collection that forbids
- **WHEN** a unit that holds pre-merge moves into a collection that forbids overrides with post-merge
- **THEN** the effective value is post-merge and names the collection level, and the unit still holds pre-merge at the same version

#### Scenario: Move of a unit with no value
- **WHEN** a unit with no value moves from a collection with a default into a collection with none
- **THEN** the effective value comes from the namespace or is post-merge, and names that level

### Requirement: Later forbid

If a wider level starts to forbid overrides, then the server SHALL use the wider value as the effective timing.

#### Scenario: Forbid after unit value
- **WHEN** a unit holds pre-merge and the namespace then forbids overrides with post-merge
- **THEN** the effective value is post-merge, names the namespace level and the unit value stays stored

### Requirement: Unit value wins

Where every wider level allows overrides, the server SHALL use the unit value as the effective timing.

#### Scenario: Unit value wins
- **WHEN** the namespace and the collection allow overrides and the unit sets pre-merge
- **THEN** the effective value is pre-merge and names the unit level

### Requirement: Inherit

If a unit has no value, then the server SHALL use the value of the narrowest wider level that sets one.

#### Scenario: Unit unset
- **WHEN** the unit has no value and the collection sets pre-merge
- **THEN** the effective value is pre-merge and names the collection level

### Requirement: Value allowlist

If a timing value is not post-merge or pre-merge, then the server SHALL refuse the write with status 400.

#### Scenario: Unknown value
- **WHEN** a write sets the value later
- **THEN** the write is refused with 400 and nothing changes

### Requirement: No timing without an effect

While the server cannot apply before the merge, the server SHALL refuse a write of pre-merge at each level with status 422 and change nothing. The scenarios of this capability that write pre-merge apply when the server can apply before the merge.

#### Scenario: Pre-merge is not available
- **WHEN** a namespace administrator sets pre-merge on a unit, a collection or a namespace and the server cannot apply before the merge
- **THEN** the write is refused with 422, the error says to use post-merge and nothing changes

### Requirement: Timing audit

When a person writes an apply timing value, the server SHALL write an audit entry with the level, the old value, the new value and the principal.

#### Scenario: Write audited
- **WHEN** a namespace administrator sets the namespace value
- **THEN** one audit entry holds the level, both values and the principal

### Requirement: Setting authorization

The server SHALL allow a write of the apply timing or of its override flag only to a principal that can manage the settings of that level.

#### Scenario: Denied setting change
- **WHEN** a principal without that permission writes the value at a level
- **THEN** the server refuses the write, changes nothing and writes a denied audit entry

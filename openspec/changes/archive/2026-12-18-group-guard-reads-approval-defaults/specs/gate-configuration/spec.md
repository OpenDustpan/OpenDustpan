## ADDED Requirements

### Requirement: The group guard reads the approval defaults

An add of a member to a group whose ID is in the approvers of an approval default SHALL need a site administrator. The refusal SHALL name the scope of the default and the group. A remove, a delete and a rename SHALL NOT be refused for an approval default. A read error of the defaults SHALL refuse the add.

#### Scenario: An add to a group of an approval default
- **WHEN** a caller with only `server:manage-groups` adds a member to a group that the approval default of the namespace acme names by ID
- **THEN** the server answers 403, and the refusal names the approval default of `namespace/acme` and the group

#### Scenario: A remove from a group of an approval default
- **WHEN** the same caller removes a member from that group
- **THEN** the group guard allows the remove on the grants check alone

#### Scenario: The approval defaults cannot be read
- **WHEN** the read of the approval defaults fails during an add of a member
- **THEN** the server refuses the add

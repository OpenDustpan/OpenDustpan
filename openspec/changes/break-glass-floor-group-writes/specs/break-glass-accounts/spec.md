## ADDED Requirements

### Requirement: floor-on-group-member-removal

If a removal of a member from a group lowers the count of working break-glass accounts of a scope and leaves fewer than two, then the server SHALL refuse the removal in its write transaction and answer 409 with the code principal.no-working-break-glass.

#### Scenario: Removal that leaves one working account is refused
- **WHEN** a site administrator removes a break-glass person from the group that gives the person the site administrator grant, and exactly two working break-glass accounts exist
- **THEN** the server answers 409 with principal.no-working-break-glass, keeps the membership and writes an audit entry for the refused change

#### Scenario: Removal that leaves two working accounts passes
- **WHEN** a site administrator removes a break-glass person from that group and three working break-glass accounts exist
- **THEN** the server accepts the removal and writes an audit entry

#### Scenario: Removal from a group with no admin-role grant
- **WHEN** one working account exists and a site administrator removes a break-glass person from a group that holds no admin-role grant
- **THEN** the server accepts the removal and runs no count

#### Scenario: Parallel removals
- **WHEN** three working break-glass accounts exist through one group and two removals of two of them run in parallel
- **THEN** at most one removal commits and the other answers 409 with principal.no-working-break-glass

### Requirement: floor-on-group-deletion

If a deletion of a group lowers the count of working break-glass accounts of a scope and leaves fewer than two, then the server SHALL refuse the deletion in its write transaction and answer 409 with the code principal.no-working-break-glass.

#### Scenario: Deletion that leaves one working account is refused
- **WHEN** a site administrator deletes the group that gives two of three break-glass accounts their grant
- **THEN** the server answers 409 with principal.no-working-break-glass, and the group, its memberships and its grants stay

#### Scenario: Deletion of a namespace admin group on the hosted service
- **WHEN** an administrator deletes a group that holds the role admin on namespace A and gives one of two break-glass principals of A that role
- **THEN** the server answers 409 with principal.no-working-break-glass and the count of another namespace is unchanged

### Requirement: group-floor-refusal-audited

Each refusal of a guarded group write SHALL write a separate denied audit entry after the rollback of the write, and SHALL change no row of the write. The entry is best effort: when the write of the entry fails, the server SHALL write a log line and count the failure in the audit failure metric.

#### Scenario: Refusal writes one audit entry
- **WHEN** the server refuses a removal of a member or a deletion of a group
- **THEN** the audit log holds one entry with the action of the route and the object of the write, and the data is unchanged

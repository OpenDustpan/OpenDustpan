## ADDED Requirements

### Requirement: Token-right grant stores its approved reach

When a grant gives a role with principal:manage-tokens on a principal, the server SHALL store, in the write transaction of the grant, the reach of that principal that the cover check approved, as a sorted set of action and object pairs.

#### Scenario: Covering grant stores the approved reach
- **WHEN** the caller reach covers the target reach for a direct grant or a group grant
- **THEN** the server stores the grant with its approved reach

#### Scenario: Server-made grant stores the reach of its role
- **WHEN** the server writes a grant with no cover proof, for the first administrator, the temporary site administrator, a demo user or a housekeeping grant `grt-housekeeping-*`
- **THEN** the server stores the reach that the role of the grant gives on its object, computed in the write transaction by the store

#### Scenario: Server-made grant of a role with no delegation action stores the empty set
- **WHEN** the server writes a grant with no cover proof whose role holds no delegation action, for a demo user or a housekeeping grant `grt-housekeeping-*`
- **THEN** the server stores the empty set, which is the reach of that role, computed in the write transaction by the store

#### Scenario: Given reach that differs from the reference is refused
- **WHEN** a caller of the store gives a reach that differs from the reach of the cover proof, or, with no cover check, from the reach of the role
- **THEN** the store refuses the grant and stores no row

#### Scenario: Access review shows approved reach
- **WHEN** a caller reads the access review of a principal
- **THEN** the review lists the approved reach of each grant

#### Scenario: Backup keeps the approved reach
- **WHEN** an operator makes a backup and restores it
- **THEN** each restored grant has the approved reach that it had in the backup

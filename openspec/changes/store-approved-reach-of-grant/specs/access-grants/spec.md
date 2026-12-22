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

#### Scenario: Delegation grant with no cover proof stores a reach that is not empty
- **WHEN** an administrator grants a role with principal:manage-tokens, or any caller grants such a role on an object that is not a service principal, so that the cover check gives no proof
- **THEN** the server stores the reach of the target principal for a service principal, or else the reach that the role gives on its object, computed in the write transaction, and never the empty set

#### Scenario: Grant on a disabled principal stores its reach once enabled
- **WHEN** an administrator, or a caller whose reach covers the target reach, grants a role with principal:manage-tokens on a disabled service principal
- **THEN** the server allows the grant and stores the reach that the principal has once it is enabled, computed in the write transaction from the stored grants as if the principal were enabled
- **AND** after an enable with no other change, the reach of the principal is not larger than the approved reach

#### Scenario: Same role and object store the same reach on each path
- **WHEN** the server grants site-administrator on the installation to the first administrator, and an administrator grants the same role on the same object through the grant API
- **THEN** both grants store the same approved reach

#### Scenario: Given reach that differs from the reference is refused
- **WHEN** a caller of the store gives a reach that differs from the reference reach of the write: the cover proof, the reach of the target principal, the reach of the role, or the empty set for a role with no delegation action only
- **THEN** the store refuses the grant and stores no row

#### Scenario: Access review shows approved reach
- **WHEN** a caller reads the access review of a principal
- **THEN** the review lists the approved reach of each grant

#### Scenario: Backup keeps the approved reach
- **WHEN** an operator makes a backup and restores it
- **THEN** each restored grant has the approved reach that it had in the backup

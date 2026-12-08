## ADDED Requirements

### Requirement: Full sync setting

When a site administrator with a fresh authentication turns full sync on, the server SHALL treat every group as trusted from the identity provider.

#### Scenario: Turn on
- **WHEN** full sync is turned on
- **THEN** the identity provider can add members to every group and an audit entry is written

#### Scenario: Closed group with full sync
- **WHEN** full sync is on and the identity provider adds a member to a group that a person closed with the switch
- **THEN** the server refuses the add and writes an audit entry that names the closed switch

#### Scenario: Turn off
- **WHEN** full sync is turned off
- **THEN** groups that are not trusted refuse the add again, removals that were final stay final, and an audit entry is written

### Requirement: Final removals

While full sync is on, the server SHALL make each removal by the identity provider final with no suspension.

#### Scenario: Removal from protected group
- **WHEN** the identity provider removes a member from a protected group
- **THEN** the membership ends at once and no suspended row exists

### Requirement: Full sync needs a fresh step

If the caller has no fresh authentication, then the server SHALL refuse the full sync change with 403.

#### Scenario: Stale step
- **WHEN** a caller with a stale step changes full sync
- **THEN** the server answers 403 mfa.fresh-step-required

#### Scenario: No factor
- **WHEN** a person of the OAuth or trusted-header method with no enrolled factor changes full sync
- **THEN** the server answers 403 mfa.fresh-step-required and names the factor path

#### Scenario: No action
- **WHEN** a caller without server:manage-sign-in changes full sync
- **THEN** the server answers 403

### Requirement: Break-glass exempt

While full sync is on, the server SHALL keep each break-glass account unchanged.

#### Scenario: Sync over break-glass
- **WHEN** full sync processes a break-glass account
- **THEN** the account stays unchanged

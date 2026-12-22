# idp-full-sync Specification

## Purpose
A site administrator can trust the identity provider for every group of the installation and make its removals final. This specification defines the setting, who can change it and its limits.

## Requirements

### Requirement: Full sync setting

When a site administrator turns full sync on, the server SHALL treat every group as trusted from the identity provider.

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

While the setting `freshAuthEnabled` is on, if the caller has no fresh authentication, then the server SHALL refuse the full sync change with 403.

#### Scenario: Stale step
- **WHEN** a caller with a stale step changes full sync
- **THEN** the server answers 403 mfa.fresh-step-required

#### Scenario: No factor
- **WHEN** a person of the OAuth or trusted-header method with no enrolled factor changes full sync
- **THEN** the server answers 403 mfa.fresh-step-required and names the factor path

#### Scenario: No action
- **WHEN** a caller without server:manage-sign-in changes full sync
- **THEN** the server answers 403

### Requirement: Only a site administrator changes full sync

If the caller does not hold each action of the role `site-administrator` on the installation, then the server SHALL refuse the full sync change with 403 and write an audit entry.

#### Scenario: Custom role with the setting actions
- **WHEN** a caller with `server:manage-settings` and `server:manage-sign-in`, but not each action of a site administrator, changes full sync
- **THEN** the server answers 403 and full sync does not change

### Requirement: Only the database sets full sync

The server SHALL refuse to start when a flag, an environment variable or the configuration file sets full sync.

#### Scenario: Static value
- **WHEN** the static layer sets full sync
- **THEN** the server does not start, and the error names the key

#### Scenario: Restore
- **WHEN** a caller restores a backup with another value of full sync
- **THEN** the live value of full sync stays, also when the caller holds `server:restore-access`

### Requirement: Break-glass exempt

While full sync is on, the server SHALL keep each break-glass account unchanged.

#### Scenario: Sync over break-glass
- **WHEN** full sync processes a break-glass account
- **THEN** the account stays unchanged

### Requirement: Open a closed group

The closed switch of a group is the only stop for the identity provider while full sync is on. When a caller opens a closed group, the server SHALL check in the write transaction that the reach of the caller covers the reach of the group, and that the caller holds `server:manage-sign-in` when the group is protected.

#### Scenario: Group manager opens a protected group
- **WHEN** a caller with `server:manage-groups` and a reach that does not cover a closed protected group opens the group
- **THEN** the server answers 403 and the group stays closed

#### Scenario: Rename races a close
- **WHEN** a caller renames an open group and another caller closes it first
- **THEN** the group stays closed

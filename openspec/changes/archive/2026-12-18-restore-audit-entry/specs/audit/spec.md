## ADDED Requirements

### Requirement: A restore of an earlier state writes an audit entry

The server SHALL append one audit entry of the kind `change`, the action
`unit:write` and the outcome `success` in the transaction that makes the
restored state of an OpenTofu workspace or a Pulumi stack current. The entry
SHALL name the principal, the unit and its stable ID, the new state version as
its version, and the changes `restored-from` and `state-version`. A refused,
failed or retried restore SHALL NOT write this entry.

#### Scenario: Restore an OpenTofu state version
- **GIVEN** a workspace with the state versions `sv-1` and `sv-2`, and `sv-2` is current
- **WHEN** a person restores `sv-1` and the server writes `sv-3`
- **THEN** the audit log holds one `change` entry of `unit:write` with the version `sv-3`, the change `restored-from` `sv-1` and the change `state-version` `sv-3`

#### Scenario: Restore a Pulumi stack version under a gate
- **GIVEN** a stack with the versions 1 and 2, and a warn gate on the operation kind `rollback`
- **WHEN** a person restores version 1 and the server writes version 3
- **THEN** the audit log holds one `change` entry with the version `3`, the change `restored-from` `1`, the change `update` with the update ID, and the change `gate-decision` with the decision record ID

#### Scenario: Refused restore
- **WHEN** the lock of another principal or a gate refuses the restore
- **THEN** the audit log holds no `change` entry for it

### Requirement: The entry of a restore names the update and the gate decision

A Pulumi restore entry SHALL name the update with the change `update`. When the
state.write gates wrote a decision record for the restore, the entry SHALL name
it with the change `gate-decision`.

#### Scenario: Gates off
- **WHEN** the state.write gates are off and a person restores a version
- **THEN** the entry has no change `gate-decision`

### Requirement: The store refuses an entry that does not fit the restore

The store SHALL refuse an entry of a restore that does not name the unit, the
new version and the copied version of the restore, or that is not a `change`
with the outcome `success`. It SHALL then write nothing.

#### Scenario: Hostile entry at the store
- **WHEN** a caller gives the store an entry of another namespace, another unit, another version, with no copied version, or with the outcome `denied`
- **THEN** the store refuses it, the state stays as it was, and no entry is stored

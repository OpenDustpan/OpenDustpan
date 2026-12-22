# profile-lifecycle Specification

## Purpose
A person deletes a profile, lists the deleted profiles, and restores one by its ID within its retention period. Deletion protection and the reads of other live profiles stop a delete. After the retention period the server purges the profile with its revisions, its reads and its data key, as a housekeeping principal with a stored grant. Rename, clone and an early purge by a person are not part of this capability.

## Requirements

### Requirement: A delete is a soft delete with a recovery window

When a caller with profile:manage deletes a profile, the server SHALL free its name at once, keep its ID, revisions, settings and data key, and record the end of its recovery window, which is the delete time plus the soft-delete retention (30 days by default).

#### Scenario: Delete and list
- **WHEN** a caller deletes the profile aws-prod
- **THEN** the list of deleted profiles holds aws-prod with its ID, its delete time and its purgeAfter time, and its audit entry holds purgeAfter

### Requirement: A delete of a profile in use fails

If the newest revision of a live profile imports or reads a profile, then the server SHALL refuse the delete of that profile with profile.ErrInUse, name each referrer with its revision, change nothing and write an audit entry with the outcome failure.

#### Scenario: Imported profile
- **WHEN** a caller deletes the profile b and the live profile a imports b
- **THEN** the server answers 409 with profile.in-use that names a, b stays live, and an audit entry with the outcome failure names b

### Requirement: Deletion protection refuses each delete

While the deletion protection of a profile is on, the server SHALL refuse each delete of the profile with profile.ErrDeletionProtected and write an audit entry with the outcome failure. Only a caller with profile:manage can turn it on or off.

#### Scenario: Protected profile
- **WHEN** a caller deletes a profile with deletion protection on
- **THEN** the server answers 409 with profile.deletion-protected and the profile stays live

#### Scenario: Turn it off
- **WHEN** a caller with profile:manage sends PATCH settings with deletionProtection false, then deletes the profile
- **THEN** the delete succeeds and the audit entry of the change holds the old and the new value

### Requirement: A restore brings a deleted profile back in its window

When a caller with profile:manage restores a deleted profile by its prf- ID within its recovery window, the server SHALL bring back the profile with its ID, name, revisions, settings and data key.

#### Scenario: Restore in the window
- **WHEN** a caller restores a profile one hour after its delete
- **THEN** the profile is live, an open reads its values, and it is not in the list of deleted profiles

#### Scenario: Restore after a purge
- **WHEN** a caller restores a profile that the purge removed
- **THEN** the server answers 404 with profile.not-found

#### Scenario: Restore onto a name in use
- **WHEN** a live profile holds the name of the deleted profile
- **THEN** the server answers 409 with profile.conflict that names the live profile, and changes nothing

#### Scenario: Restore by a name
- **WHEN** a caller sends a restore with a profile name in place of the ID
- **THEN** the server answers 400 with profile.invalid

### Requirement: The purge removes a profile after its window

When the recovery window of a deleted profile ends, the purge schedule SHALL delete the profile, its revisions, each read that names it and its data key in one transaction, as the housekeeping principal of the purpose profile-purge, and SHALL keep the audit entries.

#### Scenario: Purge after the window
- **WHEN** the purge runs after the recovery window of a profile ended
- **THEN** no revision, no read and no data key of the profile is left, and an audit entry with the action profile:purge names the profile

#### Scenario: Grant revoked
- **WHEN** the grant of housekeeping-profile-purge on a namespace is revoked
- **THEN** the purge skips the profiles of that namespace and writes an audit entry with the outcome denied

## ADDED Requirements

### Requirement: A static secret has an access

The server SHALL accept `$access` with the value `read` or `write` on an entry with `$secret` or `$sealed`. The server SHALL refuse every other value, and `$access` on a plain value, with 422.

#### Scenario: Show the access
- **WHEN** a caller reads a profile with a read secret, a write secret and a secret with no access
- **THEN** the entries show `read`, `write` and `read+write (default)`

#### Scenario: Access on a plain value
- **WHEN** a caller saves an entry with `$value` and `$access`
- **THEN** the server answers 422 with `profile.invalid`, and the message names the path

### Requirement: A change of the access needs profile:open

If a save, a rollback, a tag move or a retract changes the access under which a stored secret is available, and the caller lacks `profile:open`, then the server SHALL refuse it with 403 and write a denied audit entry.

#### Scenario: Write secret becomes a read secret
- **WHEN** a caller with only `profile:write` changes `$access: write` to `$access: read`
- **THEN** the server answers 403 with `profile.routing-change-needs-open` and stores nothing

#### Scenario: Sealed text moves to another access
- **WHEN** a caller with only `profile:write` copies the `$sealed` text of a write entry into a read entry
- **THEN** the server answers 403 with `profile.routing-change-needs-open` and stores nothing

### Requirement: Two separate flags

The server SHALL accept `$allowUntrustedPreviews: true` only on a static secret with `$access: read`, and `allowUntrustedPreviews: true` on a login block. The server SHALL accept `$allowReviewUnitApplies: true` only on a static secret with `$access: write`.

#### Scenario: Flag that does not fit
- **WHEN** a caller sets the preview flag on a write entry or on an entry with no access, or the apply flag on a read entry
- **THEN** the server answers 422 with `profile.invalid`, and the message names the path and the access that the flag needs

#### Scenario: Show the flags
- **WHEN** a caller reads a profile with one flag of each kind
- **THEN** each entry and each login block shows both facts, true or false

### Requirement: Only the profile owner changes a flag

If a create, a save, a rollback, a tag move or a retract makes a flag change, and the caller lacks `profile:manage`, then the server SHALL refuse it with 403, store nothing and write a denied audit entry. A flag change is a flag that is set or cleared, the removal of an entry with a flag, a stored secret that another entry held before and that now has a flag, and a change of a login block with a flag or of a value that it reads.

#### Scenario: Set and clear
- **WHEN** a caller with `profile:write` and `profile:open` sets or clears a flag
- **THEN** the server answers 403 with `profile.flag-change-needs-manage`, the message names the entry, and the audit log holds a denied entry

#### Scenario: Stored secret copied into a flagged entry
- **WHEN** a caller with `profile:write` and `profile:open` puts the `$sealed` text of another entry into a flagged entry
- **THEN** the server answers 403 with `profile.flag-change-needs-manage` and stores nothing

#### Scenario: Tag move
- **WHEN** a caller without `profile:manage` moves a tag to a revision that has a flag which the revision before does not have
- **THEN** the server answers 403 and the tag stays

#### Scenario: Rollback to a revision with a flag
- **WHEN** a caller without `profile:manage` rolls back to a revision that has a flag which the newest revision does not have
- **THEN** the server answers 403 and stores nothing

#### Scenario: New plain secret
- **WHEN** a caller with only `profile:write` puts a new `$secret` into a flagged entry and keeps its `$id`
- **THEN** the server stores the revision and the flag stays

#### Scenario: Audit entry
- **WHEN** a caller with `profile:manage` and `profile:write` sets one flag and clears another
- **THEN** the audit log holds one entry for each flag, with the entry ID, the name of the flag and the value before and after

### Requirement: A default access gives a warning

When a profile holds an entry with `$access: write` and an entry with no access, the profile API SHALL show a warning with the number of secrets that have no access.

#### Scenario: Three secrets with no access
- **WHEN** a caller reads a profile with one write secret and three secrets with no access
- **THEN** the answer has the warning "3 entries have no access. Plans receive them."

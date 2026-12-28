# profile-entry-ids Specification

## Purpose
Give each entry map and each login block of a profile a stable ID, so that a rename or a move keeps it and a stored secret stays bound to its entry. It stops at the entry map: a plain value with no map has no ID, and an ID is not valid in another profile.

## Requirements

### Requirement: Each entry has a stable ID

When a caller saves a profile, the server SHALL write an ID into each entry map and each login block that has none. The ID SHALL stay the same across revisions, renames and moves.

#### Scenario: Rename and move
- **WHEN** a caller saves a document where an entry with its `$id` has another key and another parent map
- **THEN** the profile API shows the same ID at the new path

#### Scenario: Rollback
- **WHEN** a caller removes an entry and then rolls back to the revision that holds it
- **THEN** the entry has the ID that it had in that revision

#### Scenario: Rollback to a revision with no IDs
- **WHEN** a caller rolls back to a revision that has entries with no ID
- **THEN** the new revision has a new ID for each of them

#### Scenario: Remove and add again
- **WHEN** a caller removes an entry in one save and adds an entry with the same path and no `$id` in a later save
- **THEN** the new entry has another ID

### Requirement: A caller cannot choose an ID

If a document of a create or a save holds an ID that the replaced revision does not hold, or holds one ID two times, then the server SHALL refuse the save with 400 and store nothing.

#### Scenario: Unknown ID
- **WHEN** a caller creates a profile with an `$id`, or saves an `$id` of another profile
- **THEN** the server answers 400 with `profile.invalid`, and the message says to remove `$id` for a new entry

#### Scenario: Copied entry
- **WHEN** a caller copies an entry with its `$id` to a second path
- **THEN** the server answers 400 with `profile.invalid`, and the message names both paths

### Requirement: The API shows the ID

The profile API SHALL show the ID of each entry map and of each login block of a revision.

#### Scenario: Read
- **WHEN** a caller with `profile:read` reads a profile
- **THEN** each entry map and each login block has its ID, and a plain value with no entry map has none

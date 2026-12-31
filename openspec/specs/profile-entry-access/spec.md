# profile-entry-access Specification

## Purpose
Say which jobs can get each static secret of a profile, which login blocks and secrets an untrusted preview or the apply of a review unit can get, and who can change this. It stops at the record: no job opens a profile yet, and `$access` does not limit a person with `profile:open`.

## Requirements

### Requirement: A static secret has an access

The server SHALL accept `$access` with the value `read` or `write` on an entry with `$secret` or `$sealed`. The server SHALL refuse every other value, and `$access` on a plain value, with 400.

#### Scenario: Show the access
- **WHEN** a caller reads a profile with a read secret, a write secret and a secret with no access
- **THEN** the entries show `read`, `write` and `read+write (default)`

#### Scenario: Access on a plain value
- **WHEN** a caller saves an entry with `$value` and `$access`
- **THEN** the server answers 400 with `profile.invalid`, and the message names the path

### Requirement: A stored secret is bound to its entry

If a create, a save, a rollback, a tag move or a retract puts a stored secret under an entry ID or an access that it did not have in the document before, and the caller lacks `profile:open`, then the server SHALL refuse it with 403 and write a denied audit entry. A `$secret` in plain text of the same request SHALL need no `profile:open` under this requirement. The rule of main for a changed value that an export or a block reads stays.

#### Scenario: Retract that moves a tag
- **WHEN** a caller with `profile:manage` and no `profile:open` retracts a revision, and a tag moves to a revision where a secret has another access
- **THEN** the server answers 403 with `profile.routing-change-needs-open`, and the tag and the revision stay

#### Scenario: Write secret becomes a read secret
- **WHEN** a caller with only `profile:write` changes `$access: write` to `$access: read`
- **THEN** the server answers 403 with `profile.routing-change-needs-open` and stores nothing

#### Scenario: Sealed text moves to another access
- **WHEN** a caller with only `profile:write` copies the `$sealed` text of a write entry into a read entry
- **THEN** the server answers 403 with `profile.routing-change-needs-open` and stores nothing

#### Scenario: Sealed text comes back in a later save
- **WHEN** a caller with only `profile:write` removes a write entry in one save and adds a read entry with its `$sealed` text in the next save
- **THEN** the second save answers 403 with `profile.routing-change-needs-open` and stores nothing

#### Scenario: Swapped IDs
- **WHEN** a caller with only `profile:write` swaps the `$id` of two entries with different stored secrets
- **THEN** the server answers 403 with `profile.routing-change-needs-open` and stores nothing

#### Scenario: Another text for the same bytes
- **WHEN** a caller saves a `$sealed` text whose base64 is not the canonical form
- **THEN** the server answers 400 with `profile.invalid`

#### Scenario: Tag made again
- **WHEN** a caller with only `profile:write` deletes a tag and creates it again on a revision with a secret
- **THEN** the server answers 403 with `profile.routing-change-needs-open`

#### Scenario: Refusal says what to do
- **WHEN** the server refuses a stored secret that is not bound to its entry
- **THEN** the message names the entry and the missing action `profile:open`, and for a `$sealed` text with no `$id` it says to read the profile again and to keep the `$id` line

#### Scenario: Revision with no IDs
- **WHEN** a caller with only `profile:write` saves, rolls back or moves a tag, and one of the two revisions has a stored secret in an entry with no ID
- **THEN** the server answers 403 with `profile.routing-change-needs-open`, and a caller with `profile:open` can make the change

#### Scenario: Both rules
- **WHEN** a caller with only `profile:write` makes a change that breaks the flag rule and this rule
- **THEN** the server answers 403 with `profile.flag-change-needs-manage`, and the denied audit entry names both actions

#### Scenario: Same secrets
- **WHEN** a caller with only `profile:write` rolls back, or moves a tag, between two revisions whose secrets have the same bytes, IDs and accesses, and whose exports and login blocks are the same
- **THEN** the server accepts the change

### Requirement: The access follows an expression

The server SHALL give a value of an expression only to an access that each secret it reads allows, directly or through other expressions. A value of an expression SHALL have no flag.

#### Scenario: Expression reads a write secret
- **WHEN** a plain value is an expression that reads a write secret
- **THEN** the profile API shows the access `write` for that value

#### Scenario: Path under another expression
- **WHEN** `g` holds a write secret `k`, `m` is `${ values.g }` and `x` is `${ values.m.k }`
- **THEN** the profile API shows the access `write` for `x`, and the merged tree of an open has the access `write` and the secret mark for `x`

#### Scenario: Expression reads an import
- **WHEN** an expression reads a value that the document does not hold, or a map with a later expression
- **THEN** the read of the revision shows the access `unknown`, and the merged tree of an open has the computed access

#### Scenario: Expression that computes null
- **WHEN** an expression that reads a write secret computes null, and another expression looks if its key is there
- **THEN** the merged tree of an open has the access `write` and the secret mark for the second value

#### Scenario: Computed null over a value of an import
- **WHEN** an expression that reads a write secret computes null, and an import gives a plain value at, under or above its key
- **THEN** a plan gets the same values as when the expression computes another value

#### Scenario: Plain value over a computed null
- **WHEN** a profile puts a plain value at a key where an expression of its import computed null
- **THEN** the value has no access, because it tells nothing about the expression

#### Scenario: Never-store value decides if a path has a value
- **WHEN** an expression of an import reads a never-store value, and its result decides if a path of the merged tree has a value
- **THEN** an open that asks this path, or all paths, answers 422 with `profile.never-store` and the same text for each result with which the open does not fail with another error

#### Scenario: Literal secret of an import that the profile replaces
- **WHEN** a profile replaces a literal secret of an import with a plain value or a map
- **THEN** the other values of the profile get no mark of that secret, and an open gives them

#### Scenario: Expression reads both
- **WHEN** an expression reads a read secret and a write secret
- **THEN** the profile API shows the access `none`

### Requirement: An import brings no flag

The server SHALL count only the flags of the document that holds them. The server SHALL refuse a flag on a login block that, directly or through other expressions, reads a value which its own document does not hold, that reads the output of another block, that names another login block, or that reads a secret with the access `write`.

#### Scenario: Import of a flagged entry
- **WHEN** a profile imports a profile with a flagged entry
- **THEN** the merged tree of an open of the importing profile has the access of the entry and no flag

#### Scenario: Flagged block that reads an import
- **WHEN** a caller sets the flag on a login block with an input that reads a value of an import, directly or through an expression of the document
- **THEN** the server answers 400 with `profile.invalid`, and the message names the block and the path

#### Scenario: Flagged block that uses another block
- **WHEN** a caller sets the flag on a login block with an input that reads `providers.<name>`, or with the field `login`
- **THEN** the server answers 400 with `profile.invalid`, and the message names both blocks

#### Scenario: Flagged block that reads a write secret
- **WHEN** a caller sets the flag on a login block with an input that reads a secret with `$access: write`, directly or through an expression of the document
- **THEN** the server answers 400 with `profile.invalid`, and the message names the block and the path

### Requirement: A login block keeps its ID

If a change gives the ID of a login block to another block, and the caller lacks `profile:open`, then the server SHALL refuse it with 403. When one of the blocks has a flag, the change SHALL need `profile:manage` too. An ID that the server makes in the same save SHALL not count.

#### Scenario: Swapped block IDs
- **WHEN** a caller with only `profile:write` swaps the IDs of two login blocks
- **THEN** the server answers 403 with `profile.routing-change-needs-open` and stores nothing

### Requirement: Two separate flags

The server SHALL accept `$allowUntrustedPreviews: true` only on a static secret with `$access: read`, and `allowUntrustedPreviews: true` on a login block. The server SHALL accept `$allowReviewUnitApplies: true` only on a static secret with `$access: write`.

#### Scenario: Flag that does not fit
- **WHEN** a caller sets the preview flag on a write entry or on an entry with no access, or the apply flag on a read entry
- **THEN** the server answers 400 with `profile.invalid`, and the message names the path and the access that the flag needs

#### Scenario: Apply flag on a login block
- **WHEN** a caller sets the flag for the applies of review units on a login block
- **THEN** the server answers 400 with `profile.invalid`, and the message says that only a static secret with `$access: write` can hold the flag

#### Scenario: Show the flags
- **WHEN** a caller reads a profile with one flag of each kind
- **THEN** each entry shows both flags and each login block shows the preview flag, true or false

### Requirement: Only the profile owner changes a flag

If a create, a save, a rollback or a tag move makes a flag change, and the caller lacks `profile:manage`, then the server SHALL refuse it with 403, store nothing and write a denied audit entry. A flag change is a flag that is set or cleared, the removal of an entry with a flag, a stored secret under a flag that the same entry did not hold in the document before, and a change of a login block with a flag or of a value that it reads.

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
- **WHEN** a caller with only `profile:write` puts a new `$secret` into a flagged entry that no export and no block reads, and keeps its `$id`
- **THEN** the server stores the revision and the flag stays

#### Scenario: Audit entry
- **WHEN** a caller with `profile:manage` and `profile:write` sets one flag and clears another
- **THEN** the audit log holds one entry for each flag, with the entry ID, the name of the flag and the value before and after

### Requirement: A default access gives a warning

When a profile holds an entry with `$access: write` and an entry with no access, the profile API SHALL show a warning with the number of secrets that have no access.

#### Scenario: Three secrets with no access
- **WHEN** a caller reads a profile with one write secret and three secrets with no access
- **THEN** the answer has the warning "3 entries have no access. Plans receive them."

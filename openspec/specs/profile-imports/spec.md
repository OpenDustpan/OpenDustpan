# profile-imports Specification

## Purpose

A save checks each read of another profile: the import or `profiles[...]` names a live profile and revision, needs `profile:open` when it is new, and makes no cycle and no chain deeper than 16 levels. The store keeps the reads of each revision as profile IDs and answers the referrers of a profile.

## Requirements

### Requirement: A save checks each read of another profile

When a create or a save holds an import or a `profiles[...]` read, the server SHALL resolve the name to a live profile of the same namespace and the named revision or tag, and SHALL refuse the write and store nothing when the read is not a literal, names no live profile, names a tag that the profile does not have, or names a revision that does not exist.

#### Scenario: Unknown profile
- **WHEN** a save imports a profile that does not exist
- **THEN** the server answers 400 with profile.invalid that names the import, stores no revision and writes an audit entry with the outcome failure

#### Scenario: Computed name
- **WHEN** a document reads `profiles[values.name]`
- **THEN** the server answers 400 with profile.invalid

#### Scenario: Unknown tag
- **WHEN** a save imports `b@stable` and profile b has no tag stable
- **THEN** the server answers 400 with profile.invalid that names the tag

#### Scenario: Known tag
- **WHEN** a save imports `b@stable` and the tag stable of profile b names revision 1
- **THEN** the save succeeds and the revision reads profile b

### Requirement: A new read needs profile:open

If a save adds a read of a profile that the revision before did not read, and the caller lacks profile:open on the profile that it reads, then the server SHALL refuse the save with an error that wraps identity.ErrDenied and write an audit entry with the outcome denied.

#### Scenario: New import without open
- **WHEN** a caller with profile:write and no profile:open saves a new import
- **THEN** the server answers 403, stores no revision and writes a denied audit entry

#### Scenario: Kept import
- **WHEN** a caller with profile:write and no profile:open saves a revision that keeps its imports and changes a value
- **THEN** the save succeeds

### Requirement: A save refuses a cycle and a chain deeper than 16 levels

The server SHALL refuse a save whose reads reach the saved profile again with profile.ErrImportCycle that names the cycle, and a save whose chain of reads is deeper than 16 levels with profile.ErrLimit.

#### Scenario: Direct cycle
- **WHEN** a imports b, and a save of b imports a
- **THEN** the server answers 422 with profile.import-cycle and the text `b -> a -> b`

#### Scenario: Cycle through profiles
- **WHEN** a imports b, and a save of b reads `profiles["a"]`
- **THEN** the server answers 422 with profile.import-cycle

#### Scenario: Depth 17
- **WHEN** a save imports a chain of 17 levels
- **THEN** the server answers 422 with profile.limit

### Requirement: The store keeps a referrer index

The store SHALL keep the reads of each revision as profile IDs in the transaction of the write, and SHALL answer the live profiles whose newest revision reads a profile, ordered by name.

#### Scenario: Referrers follow the newest revision
- **WHEN** profile c reads a in revision 1 and not in revision 2
- **THEN** the referrers of a are empty, and revision 1 of c still reads a

#### Scenario: Reads across namespaces
- **WHEN** a write names a read of a profile of another namespace, a deleted profile or the profile itself
- **THEN** the store returns profile.ErrInvalid and stores nothing

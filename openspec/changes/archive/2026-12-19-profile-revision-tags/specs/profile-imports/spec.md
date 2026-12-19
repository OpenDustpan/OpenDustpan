## MODIFIED Requirements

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

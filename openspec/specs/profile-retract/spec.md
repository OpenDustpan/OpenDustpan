# profile-retract Specification

## Purpose
A rollback saves the document of an earlier revision as a new revision, with the rules of a save. A retract marks a revision that nobody opens, imports, tags, reveals or rolls back to, and moves its tags. The newest revision is never retracted.

## Requirements

### Requirement: A rollback is a save of an earlier document

`POST /profiles/{profile}/rollback` SHALL save the document of an earlier revision that is not retracted as a new revision, with the rules of a save: profile:write, If-Match, the read checks, and profile:open for a routing change.

#### Scenario: Rollback
- **WHEN** a caller with profile:write rolls back from revision 3 to revision 1, and the change is no routing change
- **THEN** the server answers 201 with revision 4, whose document is the document of revision 1

#### Scenario: Routing change without open
- **WHEN** a caller with profile:write and no profile:open rolls back to a revision whose exports differ
- **THEN** the server answers 403, saves nothing and writes a denied audit entry

### Requirement: A retract moves the tags of a revision

`POST /profiles/{profile}/revisions/{revision}/retract` SHALL need profile:manage and a reason, mark the revision as retracted, and move each of its tags to the replacement, or to the newest earlier revision that is not retracted. The server SHALL refuse a retract of the newest revision.

#### Scenario: Retract moves tags
- **WHEN** the tag stable names revision 2 and a caller retracts revision 2 with no replacement
- **THEN** the tag stable names revision 1, and revision 2 holds the retraction

#### Scenario: Retract of the newest revision
- **WHEN** a caller retracts the newest revision
- **THEN** the server answers 400 with profile.invalid that says to roll back first

#### Scenario: Tag move without open
- **WHEN** a caller with profile:manage and no profile:open retracts a revision whose tag moves to a revision with another import
- **THEN** the server answers 403 and writes a denied audit entry

### Requirement: Nobody uses a retracted revision

The server SHALL refuse a reveal, an import, a tag and a rollback that names a retracted revision, and SHALL keep its text readable with profile:read.

#### Scenario: Import of a retracted revision
- **WHEN** a save imports `app@2` and revision 2 of app is retracted
- **THEN** the server answers 400 with profile.invalid

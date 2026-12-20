# profile-tags Specification

## Purpose
A revision tag names one revision of a profile. The tag `latest` names the newest revision, and nobody moves it. A person with `profile:write` creates, moves and deletes up to 32 other tags. A move that is a routing change also needs `profile:open`. Each change writes an audit entry and sends `profile.tag-changed`.

## Requirements

### Requirement: A profile has revision tags

The server SHALL keep for each profile the tag `latest`, which names the newest revision, and at most 32 other tags, each with a name of 1 to 63 characters of `a-z`, `0-9`, `.`, `_` and `-` that starts with a letter. Nobody SHALL move or delete `latest`.

#### Scenario: Create, move and delete a tag
- **WHEN** a caller with profile:write puts the tag stable on revision 1, then on revision 3, then deletes it
- **THEN** each read of the tag answers the revision of the step before, and the read after the delete answers 404

#### Scenario: Move latest
- **WHEN** a caller puts or deletes the tag latest
- **THEN** the server answers 400 with profile.invalid and changes nothing

#### Scenario: Limit
- **WHEN** a profile has 32 tags besides latest and a caller puts a new tag
- **THEN** the server answers 422 with profile.limit

#### Scenario: Read a revision by a tag
- **WHEN** a caller reads `GET .../revisions/stable`
- **THEN** the server answers the revision that the tag stable names

### Requirement: A tag move that is a routing change needs profile:open

If a tag move changes the revision that the tag names to a revision whose document makes a routing change against the document before, and the caller lacks profile:open, then the server SHALL refuse the move, answer 403 with profile.routing-change-needs-open and write an audit entry with the outcome denied. A new tag SHALL compare with an empty document.

#### Scenario: Move without open
- **WHEN** a caller with profile:write and no profile:open moves a tag from a revision with no import to a revision with an import
- **THEN** the server answers 403, the tag stays, and the audit log holds a denied entry

### Requirement: Each tag change is recorded and notified

Each create, move and delete of a tag SHALL write an audit entry with the revision before and after, and SHALL send the notification profile.tag-changed, which holds no value.

#### Scenario: Audit entry and notification
- **WHEN** a caller moves the tag stable from revision 1 to revision 3
- **THEN** the audit entry holds the change `tag stable` from 1 to 3, and the notification profile.tag-changed names the tag and both revisions

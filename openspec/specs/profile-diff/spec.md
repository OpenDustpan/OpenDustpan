# profile-diff Specification

## Purpose
A diff compares two revisions of one profile, or of two profiles of one namespace. It answers the change of the text and the change of each secret path with no value, and the values only with a reveal that needs `profile:open`.

## Requirements

### Requirement: A diff compares two revisions with no secret value

`GET /profiles/{profile}/diff` SHALL compare two revisions of one profile, or of two profiles of one namespace, and SHALL answer the change of the text and, for each path of a static secret, `changed`, `unchanged`, `added` or `removed`, with no value. It SHALL need profile:read.

#### Scenario: Secret paths with no value
- **WHEN** revision 2 changes the value of db.password and adds api.key
- **THEN** the diff of revision 1 and revision 2 answers db.password changed and api.key added, with no value

#### Scenario: The same value in two profiles
- **WHEN** two profiles hold the same value of db.password, each sealed with its own key
- **THEN** the diff of the two profiles answers db.password unchanged

#### Scenario: No from
- **WHEN** a caller asks for a diff with no `from`
- **THEN** the server answers 400

### Requirement: A diff with showSecrets is a reveal

A diff with `showSecrets` SHALL need profile:open and a fresh authentication, SHALL write an audit entry of the kind reveal for each side, and SHALL answer the values of each changed path.

#### Scenario: Reveal without open
- **WHEN** a caller with profile:read and no profile:open asks for a diff with `showSecrets=true`
- **THEN** the server answers 403, answers no value and writes a denied audit entry

# mtls-trust-bundle Specification

## Purpose
This capability covers the namespace trust bundle: versioned PEM stores, rotation of the active pointer, and refusal of malformed or expired input. It stops at bundles; per-connection trust rules stay outside.

## Requirements

### Requirement: Save namespace trust bundle

When an administrator runs save-bundle, the server SHALL store the bundle as a new version under that namespace only.

#### Scenario: Save valid bundle
- **WHEN** an administrator with the namespace action and a fresh session posts a valid PEM bundle
- **THEN** the server stores a new version, keeps the prior version and writes an audit entry

### Requirement: Refuse invalid bundle

If a bundle holds malformed PEM, an expired CA or input outside the size bounds, then the server SHALL refuse the save.

#### Scenario: Refuse expired CA
- **WHEN** a bundle holds an expired CA
- **THEN** the server refuses with 400, names the CA index and stores nothing

### Requirement: Rotate bundle

When an administrator runs rotate-bundle with PATCH, the server SHALL move the active pointer to the new version.

#### Scenario: Pointer moves
- **WHEN** an administrator patches with a valid bundle, a current If-Match and an overlap of at most 24 hours
- **THEN** the server marks the new version active and states overlapEndsAt

### Requirement: Refuse stale bundle patch

If a bundle PATCH carries a stale If-Match, then the server SHALL refuse it.

#### Scenario: Stale patch
- **WHEN** the If-Match differs from the revision
- **THEN** the server refuses with 412 and keeps the active version

### Requirement: Refuse active version delete

If a caller deletes the active bundle version, then the server SHALL refuse the delete.

#### Scenario: Active delete refused
- **WHEN** a caller deletes the active version
- **THEN** the server refuses with 409

### Requirement: Fresh authentication for bundle write

If a bundle write arrives without a fresh session authentication, then the server SHALL refuse the write.

#### Scenario: Token only refused
- **WHEN** a save arrives with an access token only
- **THEN** the server refuses with 403

### Requirement: Bundle audit entries name the versions
The audit entry of a bundle save or rotate SHALL name, in its changes, the version that the write made (`version`), the change of the active version when the write changes it (`active`), and each version that the write retired to keep at most 5 versions (`retired`). The audit entry of a version delete SHALL name the deleted version (`version`). The store SHALL add these changes in the transaction of the write.

#### Scenario: Six saves, a rotate and a delete
- **WHEN** an administrator saves 6 bundles, rotates, and deletes version 4
- **THEN** the sixth save names version 6 and the retired version 2, the rotate names version 7, the active change from 1 to 7 and the retired version 1, and the delete names version 4

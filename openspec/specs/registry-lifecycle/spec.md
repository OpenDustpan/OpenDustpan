# registry-lifecycle Specification

## Purpose
A namespace administrator can withdraw a bad version of a private provider, module or Pulumi plugin and keep its record. This spec covers the four states of a version, the deprecate, yank and revoke actions, the audit entry of each move, and the list and show operations for releases and signing keys. It does not cover publication, the signature and checksum checks at publication, or changes to signing keys.

## Requirements

### Requirement: Version transitions

The server SHALL apply the same four states to providers, modules and Pulumi plugins, except that a provider or a module version has no yank. Each action requires `registry:manage` and a reason of at most 500 characters. Each move writes one audit entry.

#### Scenario: Deprecate
- **WHEN** An administrator deprecates a published version.
- **THEN** The state is `deprecated`, the index and default list include it, download succeeds and clients receive a warning where supported.

#### Scenario: Yank after deprecation
- **WHEN** An administrator yanks a published or deprecated plugin version.
- **THEN** The state is `retracted` and only the management list with the include flag shows it.

#### Scenario: Yank of a provider or module refused
- **WHEN** An administrator yanks a provider or a module version.
- **THEN** The server answers 422 with code registry.yank-unsupported, the state does not change, and the server writes one refused audit entry.

#### Scenario: Revoke from any earlier state
- **WHEN** An administrator revokes a published, deprecated or retracted version.
- **THEN** The state is `revoked` and no further state change is possible.

#### Scenario: Repeat or reverse a move
- **WHEN** An administrator requests the current state or an earlier state.
- **THEN** A repeat succeeds and writes no audit entry. A reverse move fails and writes one refused audit entry.

#### Scenario: Move out of revoked
- **WHEN** An administrator requests any state change of a revoked version.
- **THEN** The move fails with code registry.version-revoked and writes one refused audit entry.

### Requirement: Yank release

When a caller with the manage grant yanks a published or deprecated plugin release, the server SHALL remove the version from the index and keep the download.

#### Scenario: Yank keeps download
- **WHEN** A caller with the manage grant yanks a published plugin version with a reason.
- **THEN** The version leaves the index, the archive download still succeeds, and the record stays.

#### Scenario: Yanked plugin still downloads
- **WHEN** A client requests the plugin archive of a yanked version.
- **THEN** The Pulumi plugin download succeeds.

#### Scenario: Yank unknown version
- **WHEN** A caller yanks a version that is not present.
- **THEN** The server answers 404 with code registry.not-found.

#### Scenario: Yank without grant
- **WHEN** A caller without the manage grant yanks a version.
- **THEN** The server answers 403 with code access.denied.

#### Scenario: Repeated yank
- **WHEN** A caller yanks a version that is already yanked.
- **THEN** The server answers success and writes no new audit entry.

#### Scenario: Yank of revoked refused
- **WHEN** A caller yanks a version that is already revoked.
- **THEN** The server answers 409 with code registry.version-revoked and writes one refused audit entry.

### Requirement: Revoke release

When a caller with the manage grant revokes a registry release, the server SHALL block each later download of that version.

#### Scenario: Revoke blocks download
- **WHEN** A caller revokes a release with a reason and a tool then requests its archive.
- **THEN** The download answers 409 with code registry.version-revoked and the record stays.

#### Scenario: Revoked version missing from index
- **WHEN** A tool resolves versions after the revoke.
- **THEN** The mirror, module index, and plugin index omit the revoked version.

#### Scenario: Revoked plugin blocked
- **WHEN** A client requests the plugin archive of a revoked version.
- **THEN** The server answers 409 with code registry.version-revoked.

#### Scenario: Revoke unknown version
- **WHEN** A caller revokes a version that is not present.
- **THEN** The server answers 404 with code registry.not-found.

#### Scenario: Revoke without grant
- **WHEN** A caller without the manage grant revokes a version.
- **THEN** The server answers 403 with code access.denied.

#### Scenario: Repeated revoke
- **WHEN** A caller revokes a version that is already revoked.
- **THEN** The server answers success and writes no new audit entry.

### Requirement: Record life cycle move

When the server applies a yank or a revoke, the server SHALL write one audit entry for that move.

#### Scenario: Audit entry
- **WHEN** The server applies a yank or a revoke.
- **THEN** The audit log holds one entry with the principal, the release, the new state, and the reason.

### Requirement: List and show releases

When a caller with the read grant lists or shows registry releases, the server SHALL return only releases of the same namespace.

#### Scenario: List releases
- **WHEN** A caller with the read grant lists releases.
- **THEN** The server returns each published or deprecated release with name, version, and state in the same namespace.

#### Scenario: Include flag
- **WHEN** A caller lists releases after a yank and a revoke.
- **THEN** The default answer omits both and the answer with the include flag shows them with a state column.

#### Scenario: List without grant
- **WHEN** A caller without the read grant lists releases.
- **THEN** The server answers 403 with code access.denied.

#### Scenario: Show release
- **WHEN** A caller shows one release version.
- **THEN** The server returns the release with its state, checksums, and signature result.

#### Scenario: Show unknown version
- **WHEN** A caller shows a version that is not present.
- **THEN** The server answers 404 with code registry.not-found.

#### Scenario: Cross-namespace read refused
- **WHEN** A caller with the read grant on a namespace shows a release that only another namespace holds.
- **THEN** The server answers 404 with code registry.not-found.

#### Scenario: List holds one namespace
- **WHEN** A caller with the read grant on a namespace lists releases and only another namespace holds releases.
- **THEN** The server answers success with no release.

### Requirement: List signing keys

When a caller with the read grant lists registry keys, the server SHALL return the trusted signing keys of the same namespace.

#### Scenario: List keys
- **WHEN** A caller with the read grant lists the registry keys.
- **THEN** The server returns each trusted key with its fingerprint.

#### Scenario: Keys list without grant
- **WHEN** A caller without the read grant lists registry keys.
- **THEN** The server answers 403 with code access.denied.

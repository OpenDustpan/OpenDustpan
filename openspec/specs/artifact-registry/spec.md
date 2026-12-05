# artifact-registry Specification

## Purpose

The registry of a namespace stores private Pulumi plugins. A principal with the registry publish action publishes a plugin archive set. A principal with the registry read action downloads an archive, and the server checks the stored bytes against their checksum before it sends a byte.

## Requirements

### Requirement: Plugin kind

The registry SHALL hold a Pulumi plugin as a release of the kind plugin, with one `.tar.gz` archive for each platform, a checksums file, a signature file and the fingerprint of the signing key.

#### Scenario: Plugin address accepted
- **WHEN** the registry checks the address of a plugin with a registry-safe name and no system
- **THEN** the check accepts the address.

#### Scenario: Plugin archive name refused
- **WHEN** a plugin archive has a name other than `pulumi-resource-<name>-v<version>-<os>-<arch>.tar.gz` for the plugin and the version
- **THEN** the server refuses the set and names the expected archive name.

### Requirement: Publish private Pulumi plugin archive set

When a namespace administrator publishes a Pulumi plugin archive set, the server SHALL check the SHA-256 values and the signature against the trusted keys of that namespace, and SHALL store no release that fails a check.

#### Scenario: Valid plugin publish
- **WHEN** a namespace administrator publishes a Pulumi plugin archive set with a registry-safe name
- **THEN** the server stores the archives with their SHA-256 values.

#### Scenario: Bad plugin name refused
- **WHEN** a publish uses uppercase letters or a leading dash in the plugin name
- **THEN** the server answers 400 that names the name rule.

### Requirement: Resolve plugin archive

When a client with an access token requests the plugin download URL of a published release, the server SHALL stream the stored archive of that namespace, name, version, OS, and arch.

#### Scenario: Valid plugin download
- **WHEN** a client with an access token requests the plugin download URL of a published plugin version for its OS and arch
- **THEN** the server streams the stored archive bytes with the stored SHA-256.

#### Scenario: Unknown OS or arch refused
- **WHEN** a client requests an OS or arch with no stored archive
- **THEN** the server answers 404 that names the plugin, version, OS, and arch.

#### Scenario: Other namespace refused
- **WHEN** a caller requests a plugin URL outside its namespace
- **THEN** the server answers 404 without naming the stored release.

### Requirement: Authorize plugin download

When a caller requests a plugin download URL, the server SHALL require registry read access on that namespace.

#### Scenario: Missing token refused
- **WHEN** the download request has no valid access token
- **THEN** the server answers 401 that names opendustpan status and writes a refused-download audit entry.

#### Scenario: No read access refused
- **WHEN** the token lacks registry read access on the namespace
- **THEN** the server answers 404 to avoid leaking existence and writes a refused-download audit entry.

#### Scenario: Bad signature refused at publish
- **WHEN** a publish carries a signature that is not valid for the checksums file, or a key that the namespace does not trust
- **THEN** the server refuses the publish and stores no release.

#### Scenario: Bad checksum refused at publish
- **WHEN** the SHA-256 of an archive is not the SHA-256 in the checksums file
- **THEN** the server refuses the publish and stores no release.

### Requirement: Corrupt stored archive refused

Before the server sends any byte of a plugin archive, the server SHALL read the stored blob and check its SHA-256 against the stored SHA-256 of the archive.

#### Scenario: Stored archive fails its checksum
- **WHEN** a client requests a plugin version whose stored blob does not match the stored SHA-256
- **THEN** the server answers 403 that says "stored archive fails its checksum", names the plugin and version and the publish API call that fixes it, sends no archive bytes, and writes an audit entry.

### Requirement: Stream plugin archive

While the server streams a plugin archive, the server SHALL send only the bytes that it checked.

#### Scenario: Blob read failure stopped
- **WHEN** the blob store fails after the check and before the end of the stream
- **THEN** the server aborts the connection and writes a failed-download audit entry with the plugin, version, OS, and arch.

#### Scenario: Missing blob refused
- **WHEN** the blob of a stored archive does not exist
- **THEN** the server sends no archive bytes and writes a failed-download audit entry.

#### Scenario: Successful download recorded
- **WHEN** the server streams a plugin archive
- **THEN** the server writes an audit entry with the principal, the namespace, the plugin, the version, and the archive SHA-256.

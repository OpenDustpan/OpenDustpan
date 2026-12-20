# registry Specification

## Purpose

The provider registry computes the h1 hash of each provider archive, reads the protocol versions from the manifest file, refuses an unsafe archive, and counts the h1 hash when it compares a release that is published again.

## Requirements

### Requirement: compute h1 hash

When a publisher publishes a provider archive, the server SHALL compute the H1 digest with the dirhash.h1 algorithm over sorted unpacked file entries and store it on the archive record.

#### Scenario: Publish stores h1
- **WHEN** a publisher publishes a provider archive with valid unpacked bytes.
- **THEN** the stored archive record holds the dirhash.h1 digest over sorted unpacked file entries and tofu providers lock reports the same digest.

#### Scenario: Republish with changed bytes refused
- **WHEN** a publisher republishes the same version with an archive of different H1.
- **THEN** the server refuses the request with 409 registry.version-exists.

#### Scenario: Large archive refused with path forward
- **WHEN** a valid provider archive exceeds 64 MB unpacked or 16 MB in one file.
- **THEN** the server refuses with 400 registry.bad-archive and the limit value and the docs step to split or shrink the archive.

### Requirement: Reject unsafe archive

When a provider archive holds an unsafe entry or exceeds the unpack limits, the server SHALL refuse the publish with 400 registry.bad-archive.

#### Scenario: Traversal entry refused
- **WHEN** an archive holds an absolute path, a dot-dot segment, or a symlink entry.
- **THEN** the server refuses the request with 400 registry.bad-archive and stores no release and leaves no file in the staging directory.

#### Scenario: Limit exceeded refused
- **WHEN** real decompressed bytes exceed 64 MB, file count exceeds 1024, one file exceeds 16 MB, or expansion exceeds 100 times compressed size.
- **THEN** the server refuses the request with 400 registry.bad-archive.

#### Scenario: Declared size lie refused
- **WHEN** zip headers declare small sizes but real decompressed bytes exceed a limit.
- **THEN** the server refuses with 400 registry.bad-archive and stores no release.

#### Scenario: Duplicate name refused
- **WHEN** an archive holds duplicate entry names or names that collide after case folding.
- **THEN** the server refuses with 400 registry.bad-archive.

### Requirement: read protocols from manifest

When a publish request names a staged file with the role manifest, the server SHALL derive the stored protocols only from the protocol_versions of that file and SHALL refuse a stated protocols list that differs.

#### Scenario: Mismatch refused
- **WHEN** stated protocols differ from the protocol_versions of the manifest file.
- **THEN** the server refuses the request with 400 registry.invalid and stores no release.

#### Scenario: Match stored
- **WHEN** stated protocols match the protocol_versions of the manifest file as an order-insensitive set with duplicates ignored.
- **THEN** the stored release holds the manifest protocols.

#### Scenario: Empty manifest list refused
- **WHEN** the manifest file lists an empty protocol list.
- **THEN** the server refuses with 400 registry.invalid.

### Requirement: Protocols without manifest

When a publish request has no manifest file, the server SHALL store the stated protocols, and SHALL refuse the publish with 400 registry.invalid when it states none.

#### Scenario: Stated protocols without manifest stored
- **WHEN** a publisher states protocols and sends no manifest file.
- **THEN** the server stores the stated protocols.

#### Scenario: No manifest and no protocols refused
- **WHEN** the request has no manifest file and the publisher states no protocols.
- **THEN** the server refuses the request with 400 registry.invalid and stores no release, as the store refuses a release with no protocol.

### Requirement: Malformed manifest

When the manifest file is larger than the manifest size limit, is not JSON, is not manifest version 1, or lists no protocol, the server SHALL refuse the publish with 400 registry.invalid.

#### Scenario: Bad manifest refused
- **WHEN** the manifest file holds malformed JSON, a version other than 1, or a body over the manifest size limit.
- **THEN** the server refuses the request with 400 registry.invalid and stores no release.

#### Scenario: Manifest checked against the checksums file
- **WHEN** the SHA256SUMS file lists the manifest file and the digest of the sent manifest differs.
- **THEN** the server refuses the request and stores no release.

#### Scenario: No manifest in the zip
- **WHEN** the zip archive holds a file named terraform-registry-manifest.json and the request has no manifest file.
- **THEN** the server does not read that file as the source of protocols.

### Requirement: Unknown protocol value

When the manifest file lists a protocol value outside the known set of 5.0 and 6.0, the server SHALL refuse the publish with 400 registry.invalid.

#### Scenario: Unknown value refused
- **WHEN** the manifest file lists a protocol value outside the known set of 5.0 and 6.0.
- **THEN** the server refuses the request with 400 registry.invalid.

### Requirement: Count H1 in equality

When the server compares a republished release with the stored release, the server SHALL include the H1 digest in the SameContent result.

#### Scenario: Same bytes republish accepted
- **WHEN** a republish carries the same H1 and the same manifest protocols.
- **THEN** the server accepts the republish as identical.

### Requirement: Concurrent republish same bytes

While a release version exists, the server SHALL compare and store a same-bytes republish inside one transaction.

#### Scenario: Race same bytes
- **WHEN** two publishers publish the same version with identical bytes at the same time.
- **THEN** both requests report the identical result and one stored release remains.

### Requirement: Concurrent republish changed bytes

While a release version exists, the server SHALL refuse a changed-bytes republish inside one transaction with 409 registry.version-exists.

#### Scenario: Race changed bytes
- **WHEN** two publishers publish the same version with different bytes at the same time.
- **THEN** one request succeeds and the other receives 409 registry.version-exists.

### Requirement: Request guards

When a publish request lacks authorization, carries a wrong content type, or exceeds the request size, the server SHALL refuse in the order 403 then 415 then 413 before unpacking. When a staged provider archive is not a zip, the server SHALL refuse it at publish with registry.bad-archive before it computes the hash.

#### Scenario: Oversize request refused
- **WHEN** a publish body exceeds 32 MB by content length or by counted chunked bytes.
- **THEN** the server refuses with 413 without unpacking and deletes staged bytes.

#### Scenario: Wrong content type refused
- **WHEN** an upload request carries a content type other than application/octet-stream.
- **THEN** the server refuses with 415 without unpacking.

#### Scenario: Archive that is not a zip refused
- **WHEN** a publish request names a staged file as the provider archive and the bytes are not a zip.
- **THEN** the server refuses with 400 registry.bad-archive before the hash and stores nothing.

#### Scenario: Denied principal refused before unpack
- **WHEN** a principal without the publish grant sends a publish request.
- **THEN** the server refuses with 403 without staging bytes.

#### Scenario: Staged bytes cleaned
- **WHEN** a publish crashes or a staged delete fails before the release stores.
- **THEN** no staged bytes remain after the restart scan.

### Requirement: Module uploads skip archive checks

When a publisher uploads a module archive, the server SHALL skip the provider unpack, H1, and manifest checks.

#### Scenario: Module skips manifest
- **WHEN** a publisher uploads a module archive through the uploads route.
- **THEN** the server stores the module release without manifest or H1 checks.

### Requirement: Show limits as effective values

Where a namespace owns releases, the server SHALL show the request and unpack limits as effective values in the API, read from the same value that the checks use.

#### Scenario: Limits visible
- **WHEN** a caller with the read grant reads the registry limits of a namespace.
- **THEN** the API reports the request limit, the unpacked size limit, the file count limit, the size limit of one file, the expansion limit and the size limit of the manifest file, each as a number with its unit.

#### Scenario: Shown value equals the check
- **WHEN** a publish exceeds a limit that the route shows.
- **THEN** the refusal names the same value that the route shows.

#### Scenario: Limits refused without the grant
- **WHEN** a caller without the read grant reads the registry limits.
- **THEN** the server refuses with 403 and shows no value.

### Requirement: Signing keys follow the namespace ID

The server SHALL keep the trusted signing keys of a namespace under the stable ID of the namespace, so that the keys follow the namespace and not its name.

#### Scenario: Rename keeps the keys
- **WHEN** a namespace is renamed.
- **THEN** the keys are listed under the new name and under no other name.

#### Scenario: Namespace made again
- **WHEN** a namespace is removed and made again under the same name.
- **THEN** the new namespace has no key of the old one.

### Requirement: Signed file URL shared URL

When one instance signs a registry file URL with the sign step, the server SHALL accept that URL with the verify step on every instance of the same installation inside 360 seconds from signing. The key SHALL be the purpose key `opendustpan registry-file-url v1` of the session key ring.

#### Scenario: Cross-instance verify
- **WHEN** one instance signs a provider file URL with the sign step and another instance receives the GET inside 360 seconds
- **THEN** the second instance returns the file bytes with HTTP 200

#### Scenario: Foreign namespace refused
- **WHEN** a caller presents a URL signed for another namespace
- **THEN** the server answers registry.signature-invalid

### Requirement: Signed file URL verify refuses bad URL

If a signed registry file URL checked by the verify step is altered, foreign, expired or of unknown version, then the server SHALL refuse it with registry.signature-invalid.

#### Scenario: Tamper refused
- **WHEN** a caller alters one byte of the signature
- **THEN** the server answers registry.signature-invalid and writes no file bytes

#### Scenario: Unknown version
- **WHEN** a caller presents v=2
- **THEN** the server answers registry.signature-invalid

#### Scenario: Expired URL
- **WHEN** a caller presents the URL after 360 seconds from signing
- **THEN** the server answers registry.signature-invalid

#### Scenario: Retired session key
- **WHEN** a caller presents a URL whose session key version is retired
- **THEN** the server answers registry.signature-invalid and writes a denied audit entry

### Requirement: Signed file URL grant at sign

When a caller without the registry read grant asks the sign step for a signed file URL, the server SHALL refuse the request.

#### Scenario: No grant
- **WHEN** a caller without the grant asks the sign step for a URL
- **THEN** the server makes no URL

### Requirement: Signed file URL store outage

When the database is not available, or the session key ring cannot give a key, the server SHALL answer a sign request in the 503 shape of database-outage-503-shape.

#### Scenario: Outage
- **WHEN** the database is down during a sign request
- **THEN** the server answers in the 503 shape of database-outage-503-shape and makes no URL

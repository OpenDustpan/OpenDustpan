## MODIFIED Requirements

### Requirement: Serve provider download

When OpenTofu downloads a published provider file, the server SHALL verify the namespace match and the SHA-256 checksum before it serves the bytes.

#### Scenario: Valid download
- **WHEN** A principal with the read grant downloads a published file from the same namespace.
- **THEN** `tofu init` fetches the archive and its checksums verify.

#### Scenario: Bad checksum at serve
- **WHEN** A stored file fails its SHA-256 check at serve time.
- **THEN** The server answers 500, writes an audit entry, flags the file, and excludes the version from the index.

#### Scenario: Damaged checksums or signature
- **WHEN** The checksums file or its detached signature differs from its published SHA-256 digest.
- **THEN** The server refuses the download before it sends any file bytes and audits the refusal.

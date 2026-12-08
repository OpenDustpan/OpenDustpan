## ADDED Requirements

### Requirement: serve releases under slug

Where a namespace owns releases, the server SHALL serve its releases under the slug formed as the lowercase stable ID with unsafe characters removed.

#### Scenario: Slug install
- **WHEN** a namespace holds a name outside the registry-safe subset of lowercase letters, digits, and hyphen.
- **THEN** clients fetch the release under the slug path with 200.

#### Scenario: Slug stable after rename
- **WHEN** a namespace renames its display name.
- **THEN** the registry slug path stays identical after the rename and the prior name path still serves existing releases.

#### Scenario: Unknown slug refused
- **WHEN** a client requests a slug that maps to no namespace.
- **THEN** the server refuses with 404 registry.not-found.

#### Scenario: Slug collision resolved
- **WHEN** two namespace IDs strip to the same slug or to an empty string.
- **THEN** the second namespace receives the slug with a short suffix and each slug maps to one namespace.

#### Scenario: Slug wins on conflict
- **WHEN** a slug equals the prior name path of another namespace.
- **THEN** the slug path serves the slug owner and the prior name path serves existing releases of the other namespace.

### Requirement: read releases by namespace name

Where a read takes a namespace name, the server SHALL derive the storage slug of that name with the one helper that publish uses, and SHALL refuse a name that fails the namespace name rules in the same way as publish.

#### Scenario: Publish then read under the same name
- **WHEN** a release is published under the namespace name X and then read under the name X.
- **THEN** the read returns the release.

#### Scenario: Unsafe name refused on read
- **WHEN** a read takes a name with a path separator, a line break, or 300 bytes.
- **THEN** the server refuses it with the refusal of publish and reads nothing.


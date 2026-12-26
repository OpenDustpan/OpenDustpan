## ADDED Requirements

### Requirement: The digest of an upload confirms no guess

The server SHALL put 32 random bytes in the sealed manifest of each uploaded file set. It SHALL show this value in no API answer, log, audit entry or error. The writer and the launcher SHALL refuse an upload without the value, a file set of the server with it, and a file set of an unknown producer.

#### Scenario: the same files two times
- **WHEN** two configuration versions get the same archive
- **THEN** their file sets have different digests, and a digest that is computed from the files alone matches neither

#### Scenario: a manifest without the value
- **WHEN** the launcher gets the manifest of an upload that has no random value, with the digest of these bytes
- **THEN** it refuses the file set and starts no step

#### Scenario: a random source that fails
- **WHEN** the random source of the server gives no bytes during an upload
- **THEN** the server stores no file set and the configuration version is not `uploaded`

### Requirement: A repeated upload keeps its file set

The server SHALL answer a repeated upload of the same bytes with its first result, and SHALL store no second file set for it.

#### Scenario: the answer was lost
- **WHEN** the CLI sends the same archive again to the same upload URL after the version is `uploaded`
- **THEN** the server answers `200`, and the version names the same file set as before

#### Scenario: other bytes
- **WHEN** a request sends other bytes to an upload URL whose version is `uploaded`
- **THEN** the server answers `403`, stores nothing and writes a denied audit entry

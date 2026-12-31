## ADDED Requirements

### Requirement: The digest of an upload confirms no guess

The server SHALL put a value in the sealed manifest of each uploaded file set that only a holder of the upload token can compute. The value SHALL be in no log, audit entry, error or column, and in no answer but the manifest that the launcher of the job gets. The server SHALL make no file set for an upload without a live upload token.

#### Scenario: the same files two times
- **WHEN** two configuration versions get the same archive
- **THEN** their file sets have different digests, and a digest that a person computes from the files and the rows of the database matches neither

#### Scenario: a manifest without the value
- **WHEN** the launcher gets the manifest of an upload that has no such value, with the digest of these bytes
- **THEN** it refuses the file set and starts no step

#### Scenario: a token that ended
- **WHEN** a request sends an archive with an upload token that ended
- **THEN** the server answers `403`, stores no file set and writes a denied audit entry

### Requirement: A repeated upload names one file set

The server SHALL end with one file set for a configuration version that gets the same bytes more than one time before its upload token ends.

#### Scenario: the server stopped between two writes
- **WHEN** the server stops after it stored the file set and before the version is `uploaded`, and the CLI sends the same archive again
- **THEN** the version becomes `uploaded`, and one file set exists for it

#### Scenario: a fault of the server
- **WHEN** the blob store fails during an upload of a good archive
- **THEN** the configuration version stays `pending`, and the same archive gets `200` when the CLI sends it again before the token ends

#### Scenario: two requests at the same time
- **WHEN** two requests send the same archive to one upload URL at the same time
- **THEN** both get `200`, and one file set exists for the version

### Requirement: Only authorized readers see the file set digest

The server SHALL disclose the digest only within the authorized unit or job. General logs, errors, metric labels and denial entries SHALL omit the digest and any blob key that contains it.

#### Scenario: a request from another job
- **WHEN** a launcher asks for a file set outside its job assignment
- **THEN** the server refuses the request and writes a denied audit entry, and neither the answer nor the entry includes the digest or blob key

#### Scenario: a background delete fails
- **WHEN** a blob store returns the blob key in an error during orphan cleanup or the removal of an unused upload
- **THEN** the worker reports the failure without the key or digest in its errors, logs or metric labels

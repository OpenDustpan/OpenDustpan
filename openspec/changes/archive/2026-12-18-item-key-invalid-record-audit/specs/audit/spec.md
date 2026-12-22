## ADDED Requirements

### Requirement: A stored item key record with no valid blob is refused with an audit entry
When the server reads an item key whose stored record names no valid blob (no blob key, or a blob version or a size out of range), the server SHALL refuse the read before it reads any blob, and SHALL write one audit entry of the kind `security` with the outcome `denied` and the action `blob:invalid-record` in the installation scope. The entry SHALL name the namespace ID as its object and SHALL NOT hold the record, the blob key or the bytes of the blob. The answer to the caller SHALL NOT change.

#### Scenario: A record with no blob key
- **WHEN** a sealed item is opened and its stored record has no blob attempt part
- **THEN** the open fails with an invalid item reference, no blob is read, and one `blob:invalid-record` entry names the namespace

#### Scenario: The store refuses the row
- **WHEN** the store adapter refuses the row of the record
- **THEN** the open fails with that error and one `blob:invalid-record` entry names the namespace

## ADDED Requirements

### Requirement: Store path sets

The server SHALL store a path set with an identifier and 1 to 64 glob patterns at one scope.

#### Scenario: Save and read
- **WHEN** a namespace administrator saves a path set net with modules/net/**
- **THEN** the read returns the ID and the patterns and the audit log holds one create entry

### Requirement: Reject invalid path sets

If a saved path set holds zero patterns, more than 64 patterns, a bad identifier or a reused wider scope identifier, then the server SHALL refuse the save with 422 and the code `gate.invalid`.

#### Scenario: Zero patterns
- **WHEN** a save holds zero patterns
- **THEN** the save is refused with 422 that names the bad value and nothing is stored

### Requirement: Refuse a stale write

When a save carries a stale If-Match version, the server SHALL refuse the write with 409 and the code `gate.version-conflict`.

#### Scenario: Stale version
- **WHEN** a save carries a stale If-Match version
- **THEN** the save is refused with 409 and the stored set is unchanged

### Requirement: Require a version for a replace

When a replace of a stored path set carries no If-Match version and no If-None-Match header, or a delete carries no If-Match version, the server SHALL refuse the write with 428.

#### Scenario: No version
- **WHEN** a save of a stored path set carries no If-Match version and no If-None-Match header
- **THEN** the save is refused with 428 and the stored set is unchanged

### Requirement: Create-only save of a path set

When a save of a path set has the header `If-None-Match: *`, the server SHALL make the path set only if it does not exist. The server SHALL check this in the transaction of the write. The server SHALL refuse each other value of the header, and the header together with If-Match.

#### Scenario: The path set does not exist
- **WHEN** a create-only save names an ID that the scope does not hold
- **THEN** the server stores the path set with version 1

#### Scenario: The path set exists
- **WHEN** a create-only save names an ID that the scope holds
- **THEN** the save is refused with 412 and the code `gate.object-exists`, and the stored set is unchanged

#### Scenario: Unclear precondition
- **WHEN** a save carries If-None-Match with a version, with more than one value, or together with If-Match
- **THEN** the save is refused with 400 and the code `request.if-none-match-invalid`, and nothing is stored

### Requirement: Refuse a glob outside the grammar

If a saved path set holds a glob that is not a clean relative path, that holds a hidden character or one of the characters `\ [ ] { } !`, or that holds `**` next to other characters in a segment, then the server SHALL refuse the save with 422 and the code `gate.invalid`, and SHALL name the position of the glob.

#### Scenario: Parent segment
- **WHEN** a save holds the glob ../secrets/**
- **THEN** the save is refused with 422 that names globs[0] and nothing is stored

### Requirement: Limit the size of a path set

If the globs of a saved path set hold more than 8 KiB, then the server SHALL refuse the save with 422 and the code `gate.limit`.

#### Scenario: Over the limit
- **WHEN** a save holds globs of 8193 bytes
- **THEN** the save is refused with 422 and nothing is stored

### Requirement: Require a fresh authentication

If the installation setting `freshAuthEnabled` is on and a write of a path set has no fresh authentication, then the server SHALL refuse the write with 403 and the code `mfa.fresh-step-required`.

#### Scenario: Access token
- **WHEN** `freshAuthEnabled` is on and a namespace administrator saves a path set with an access token
- **THEN** the save is refused with 403 and nothing is stored

#### Scenario: The setting is off
- **WHEN** `freshAuthEnabled` is off and a namespace administrator saves a path set with an access token
- **THEN** the server saves the path set and writes one audit entry

### Requirement: Deny without a grant

If a principal without a grant on the scope reads or writes a path set, then the server SHALL refuse the request with 403.

#### Scenario: No grant
- **WHEN** a principal without a grant saves a path set
- **THEN** the write gives 403 and the audit log holds one denial entry

### Requirement: Compute touches

When a change order holds a changed path list, the server SHALL set paths.touches for each in-scope path set true where one changed path matches one pattern.

#### Scenario: Network path
- **WHEN** a change edits one file of the network module with set net as modules/net/**
- **THEN** paths.touches net is true

### Requirement: Compute only

When a change order holds a changed path list, the server SHALL set paths.only for each in-scope path set true only where every changed path matches the set.

#### Scenario: Docs only
- **WHEN** a change edits only paths under docs/** with set docs as docs/**
- **THEN** paths.only docs is true

#### Scenario: Mixed paths
- **WHEN** a change edits one path under docs/** and one file of the network module with set docs as docs/**
- **THEN** paths.only docs is false

### Requirement: Missing path list

If no changed path list exists, then the server SHALL return path facts with available false.

#### Scenario: CLI write
- **WHEN** a change has no changed path list
- **THEN** the path facts carry available false, and a gate on `!context.paths.available` matches

### Requirement: Truncated paths

If the list of changed paths is incomplete before the server computes the path facts, then the server SHALL return path facts with available false. If a size limit of the document empties `paths.changed` after that, then the server SHALL keep `paths.touches` and `paths.only`, because the server computed them from the complete list.

#### Scenario: Truncated list
- **WHEN** the list of changed paths was truncated before fact computation
- **THEN** the path facts carry available false

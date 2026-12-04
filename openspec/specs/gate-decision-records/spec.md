# gate-decision-records Specification

## Purpose
This capability covers the read of a stored gate decision record, of a namespace or of the installation, through the API, and the refusal text that names the record, so that a person whose write a gate refused can see which gate refused it and why.

## Requirements

### Requirement: Read namespace record

When a caller with the namespace gate read action reads a stored decision record of the namespace, the server SHALL return the stored record.

#### Scenario: Own record
- **WHEN** a caller with the read action reads an existing record of the namespace (the readRecord call)
- **THEN** the server returns the stored record

### Requirement: Denied read

If a caller without the gate read action reads a record, then the server SHALL answer 404 with code gate.not-found and the body of an unknown ID.

#### Scenario: No read action
- **WHEN** such a caller reads an existing record
- **THEN** the server answers 404 with code gate.not-found and no record content

#### Scenario: No sign-in
- **WHEN** an unauthenticated caller reads a record
- **THEN** the server answers the same 404

### Requirement: Missing or foreign record

If a record ID is missing, expired, malformed or outside the namespace, then the server SHALL answer 404 with code gate.not-found.

#### Scenario: Foreign ID
- **WHEN** the caller reads a record ID of another namespace
- **THEN** the server answers 404 with code gate.not-found and no record content

### Requirement: Read installation record

Where a decision record explains an access limit on an installation object, the server SHALL require installation:read-gates to read it.

#### Scenario: Installation allowed
- **WHEN** a caller with installation:read-gates reads the record on the installation route
- **THEN** the server returns the record

#### Scenario: Installation denied
- **WHEN** a caller without the action reads it
- **THEN** the server answers 404 with code gate.not-found

### Requirement: Refusal names the record

If a gate refuses a state write, then the server SHALL name the decision record ID and the read route in the refusal.

#### Scenario: Denied state write
- **WHEN** a gate denies a state write
- **THEN** the error holds the record ID and the read route and no change-order command

### Requirement: Stored masked form

Where a stored fact document holds secret values, the server SHALL return each secret value in its stored masked form.

#### Scenario: Masked facts
- **WHEN** a record with secret facts is read
- **THEN** each secret value shows in its masked form

### Requirement: Prune expired records

When the caller asks to prune with a cutoff time and a batch size of 1 to 1000 records, the server SHALL delete the state.write decision records older than the cutoff, up to the batch size, ordered by record ID.

#### Scenario: Expired record is deleted
- **WHEN** a state.write record is older than the cutoff
- **THEN** the method deletes it and returns its ID

#### Scenario: Unexpired record stays
- **WHEN** a state.write record is newer than the cutoff
- **THEN** the record still reads

#### Scenario: Other record stays
- **WHEN** a record of another decision point is older than the cutoff
- **THEN** the method does not delete it

#### Scenario: Batch is bounded
- **WHEN** more records than the batch size are expired
- **THEN** the method deletes only the batch size, lowest IDs first

### Requirement: Record every evaluation

When the server evaluates state.write, the server SHALL write one decision record, also when no gate exists.

#### Scenario: No gate still records
- **WHEN** an evaluation allows with no gate and no limit
- **THEN** the server writes one record

#### Scenario: Record after prune
- **WHEN** an evaluation runs after a prune
- **THEN** the server writes a new record with a new ID

### Requirement: Held lock writes no record

When a lock request arrives while the workspace lock is held, the server SHALL skip the state.write evaluation.

#### Scenario: Retry on held lock
- **WHEN** a lock request arrives while the lock is held
- **THEN** the server answers 409 and writes no record

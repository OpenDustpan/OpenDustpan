## ADDED Requirements

### Requirement: A record before the request leaves

Before the job proxy connects to the host of an allowed request, the job proxy SHALL put the start record of the request in its buffer. It SHALL refuse a request with 503 when the buffer has no room for the records of that request.

#### Scenario: Buffer is full
- **WHEN** the server takes no records and the buffer of the job proxy is full
- **THEN** the next request gets 503 and the job proxy opens no connection to the host

#### Scenario: Request is open at the end of the phase
- **WHEN** a phase ends while an allowed request is open
- **THEN** the records of the phase show the request with `ended: false`

### Requirement: Records reach the server before the end of the phase

The job proxy SHALL send all waiting records before it answers a CONNECT to the host of the OpenDustpan server. The launcher SHALL open a new connection to end a phase.

#### Scenario: Request just before the end
- **WHEN** a step sends a request and the launcher ends the phase at once
- **THEN** the server has the record of the request in the transaction that ends the phase

#### Scenario: Server takes no records
- **WHEN** the server does not take the waiting records in 5 seconds
- **THEN** the CONNECT gets 503 with the reason `records-unavailable`

#### Scenario: Server refuses the records for good
- **WHEN** the server gives a final refusal to a batch, for example because the log of the phase is full
- **THEN** each next request of a step gets 503, a CONNECT to the server passes, and the job log has one line with the code of the refusal

### Requirement: Only the proxy session of the claim sends records

The server SHALL accept a batch of records only from a live proxy session, and SHALL store it in the proxy log of the claim of that session.

#### Scenario: Launcher session sends records
- **WHEN** a launcher session sends a batch to the records path
- **THEN** the server refuses with 403 and `wrong-session-kind` and stores nothing

#### Scenario: Claim ended
- **WHEN** a proxy session sends a batch after the end of its claim or after a takeover
- **THEN** the server refuses with `claim-lost` and stores nothing

#### Scenario: Batch sent again
- **WHEN** the job proxy sends the same batch again with the same number
- **THEN** the server answers as for the first time and counts each request one time

### Requirement: Content of a record

A stored record SHALL hold only the time, the operation, the mode, the method, the host, the canonical path, the proxy rule, the decision, a fixed reason, the status and the bytes. The server SHALL refuse a batch with any other field or with a value that is not in the allowlist of its field.

#### Scenario: Query in the path
- **WHEN** a request carries a query
- **THEN** its record holds the path with no query

#### Scenario: Hostile field
- **WHEN** a batch holds a record with an unknown reason, a control character or an unknown field
- **THEN** the server refuses the whole batch with 400, and the answer names the field and not the value

### Requirement: The records are a kind of job log

The server SHALL seal the records of a phase with an item key and SHALL keep them for the retention period of job logs.

#### Scenario: Sealed at rest
- **WHEN** a person reads the blob of a batch from the blob store
- **THEN** it shows no host and no path

#### Scenario: Retention period ended
- **WHEN** a caller reads the records after the retention period
- **THEN** the server answers 410, and the audit entry of the phase stays

### Requirement: Read the records of a phase

When a caller with `job:read` and `job:read-logs` on the unit of a job reads the proxy records of a phase, the server SHALL answer one entry for each request, in the order of the requests, in pages.

#### Scenario: List the requests
- **WHEN** a caller with both actions reads the records of a plan with one allowed and one refused request
- **THEN** the answer has two entries with host, path, rule, decision, reason, status and bytes, and the counts 1 and 1

#### Scenario: Caller cannot read logs
- **WHEN** a caller with `job:read` and without `job:read-logs` reads the records
- **THEN** the server answers 403

#### Scenario: Caller cannot read the job
- **WHEN** a caller without `job:read` reads the records
- **THEN** the server answers 404

#### Scenario: Job with no job proxy
- **WHEN** a caller reads the records of a phase that had no job proxy
- **THEN** the answer has `proxied: false` and no entry

### Requirement: One audit entry for each phase

When a phase with a job proxy ends, the server SHALL write one audit entry in the same transaction, with the counts of allowed and refused requests, the digest of the proxy rules and the proxy sessions.

#### Scenario: Phase with no request
- **WHEN** a phase with a job proxy ends and no step sent a request
- **THEN** the audit log holds one entry for the phase

#### Scenario: Phase that is canceled or lost
- **WHEN** a phase with a job proxy ends with a failure, a cancel or a lost claim
- **THEN** the audit log holds one entry for the phase

#### Scenario: Takeover
- **WHEN** a second claim takes the phase over and ends it
- **THEN** the audit log holds one entry with the counts of both claims

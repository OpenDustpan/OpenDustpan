## ADDED Requirements

### Requirement: A record before the request leaves

Before the job proxy connects to the host of an allowed request, the job proxy SHALL put the record of the request in its buffer. It SHALL complete the record when the request ends. It SHALL refuse a request with 503 when the buffer has no room for that record and its end.

#### Scenario: Buffer is full
- **WHEN** the server takes no records and the buffer of the job proxy is full
- **THEN** the next request gets 503 and the job proxy opens no connection to the host

#### Scenario: Request is open at the end of the phase
- **WHEN** a phase ends while an allowed request is open
- **THEN** the records of the phase show the request one time, with `end: "not-recorded"`

### Requirement: A connection to the server starts a send

A CONNECT to the host of the OpenDustpan server SHALL start a send of the waiting records, and SHALL NOT wait for that send. The send SHALL start at once, or at most 250 ms after the last batch when such a CONNECT started that batch too. After an error of the server, the send SHALL wait for the next try. The launcher SHALL open a new connection to end a phase.

#### Scenario: Waiting records at the end of the phase
- **WHEN** records wait and the launcher opens the connection that ends the phase
- **THEN** the job proxy starts the send at once, or at most 250 ms after the last batch when a CONNECT to the server started that batch too

#### Scenario: Server is slow to take records
- **WHEN** the server does not answer a batch and the buffer has room
- **THEN** a CONNECT to the server passes with no wait

#### Scenario: Records are lost at the end
- **WHEN** the claim ends before the server took the last records
- **THEN** the log of the coordinator names the number of lost records

#### Scenario: Server refuses the records for good
- **WHEN** the server gives a final refusal to a batch, for example because the log of the phase is full
- **THEN** each next request gets 503, also a CONNECT to the server, and the job log has one line with the code of the refusal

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

A stored record SHALL hold only the time, the operation, the mode, the method, the host, the canonical path, the proxy rule, the decision, a fixed reason, the status and the bytes. The server SHALL refuse a batch with a value that is not in the allowlist of its field, or with a record that does not have each of these fields. As for each request of the runner protocol, the server SHALL ignore a field that it does not know: it SHALL NOT store the field, and it SHALL NOT write its name or its value to a log or to the audit log.

#### Scenario: Query in the path
- **WHEN** a request carries a query
- **THEN** its record holds the path with no query

#### Scenario: Hostile field
- **WHEN** a batch holds a record with an unknown reason or a control character
- **THEN** the server refuses the whole batch with 400, and the answer names the field and not the value

#### Scenario: Missing field
- **WHEN** a record has no reason, or has it under a name that the server does not know
- **THEN** the server refuses the whole batch with 400 and stores no record with an empty reason

#### Scenario: Field of a later release
- **WHEN** a batch holds a field that the server does not know
- **THEN** the server stores the batch without this field, and no log line and no audit entry holds its value

### Requirement: The records are a kind of job log

The server SHALL seal the records of a phase with an item key and SHALL keep them for the retention period of job logs.

#### Scenario: Sealed at rest
- **WHEN** a person reads the blob of a batch from the blob store
- **THEN** it shows no host and no path

#### Scenario: Retention period ended
- **WHEN** a caller reads the records after the retention period
- **THEN** the server answers 410, and the audit entry of the phase stays

### Requirement: Read the records of a phase

When a caller with `job:read` and `job:read-logs` on the unit of a job reads the proxy records of a phase, the server SHALL answer one record for each request, in the order of the requests, in pages. It SHALL NOT show the start and the end of a request as two records.

#### Scenario: List the requests
- **WHEN** a caller with both actions reads the records of a plan with one allowed and one refused request
- **THEN** the answer has two records with host, path, rule, decision, reason, status and bytes, and the counts 1 and 1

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

### Requirement: Credentials stay with the job proxy

The server SHALL refuse an unbound credential, client certificate or CA
before proxy handoff, assignment and pool credential release. Only the job
proxy SHALL receive resolved proxy credentials. Assignments SHALL carry
references only.

#### Scenario: An export cannot be bound
- **WHEN** a rule names a missing, ambiguous or wrong-kind export
- **THEN** the service fails with `jobproxy.ErrCredential`, the runner gets 422 rules-not-renderable and one denied event, and no request reaches the target

#### Scenario: An attached profile supplies the credential
- **WHEN** a live proxy session of the authorized job requests an allowed service
- **THEN** the proxy injects the credential, the tool gets a placeholder and no value reaches the launcher, logs, records or audit

### Requirement: Both consumers use the same state version

For profile output reads inside one namespace the server SHALL derive the
job and namespace from the live session claim and authorize each open.
It SHALL pin the first state version per job attempt and source.

#### Scenario: Both sessions read one source
- **WHEN** the launcher and proxy open profiles for the same attempt and source, even concurrently
- **THEN** each gets only its own exports from the same state version and each read has a separate audit entry with consumer and version

#### Scenario: The pinned version becomes inaccessible
- **WHEN** the second open cannot read that version under current rules
- **THEN** the server refuses the open, releases no value and requests a new attempt

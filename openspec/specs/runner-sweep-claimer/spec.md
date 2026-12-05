# runner-sweep-claimer Specification

## Purpose

A runner of a pool with the sweep purpose claims an unmanaged sweep, runs it, and uploads the sweep report through its job session. The server bounds and checks the report, ends the sweep with the report in one step, and records each refusal.

## Requirements

### Requirement: claim-sweeps-by-purpose

When a runner of a pool polls, the server SHALL claim only a durable operation whose kind matches the purpose of the pool.

#### Scenario: Sweep pool claims a sweep operation
- **WHEN** a runner of a pool with the sweep purpose polls while a sweep operation of that pool waits
- **THEN** the server answers 200 with sweep work that names no service account.

#### Scenario: Purpose mismatch gets no work
- **WHEN** a runner polls a pool whose purpose does not match the operation kind
- **THEN** the server answers 204 and leaves the operation queued.

#### Scenario: Purpose changes during a claim
- **WHEN** the purpose of a pool changes while a claim runs
- **THEN** the server reads the new purpose in the claim transaction and answers 204 for a kind that no longer matches.

### Requirement: claim-advances-the-sweep

When the server claims a sweep for a runner, the server SHALL move the sweep to running before it gives the work, or give no work.

#### Scenario: Queued sweep claimed
- **WHEN** a runner polls and claims the operation of a sweep that is queued
- **THEN** the server applies the event dispatch and then the event claim, the sweep is running, and the poll answers 200 with the work.

#### Scenario: Dispatched sweep claimed
- **WHEN** a runner claims the operation of a sweep that is dispatched, after a claim that lapsed between the two events
- **THEN** the server applies the event claim, the sweep is running, and the poll answers 200.

#### Scenario: Takeover of a running sweep
- **WHEN** a runner claims the operation of a sweep that is running, after its claim lapsed
- **THEN** the sweep stays running with the new claim, and the poll answers 200.

#### Scenario: Cancel wins the race
- **WHEN** a person cancels the sweep after the durable claim and before the state move
- **THEN** the state move returns ErrTransition, the server releases the durable claim, the poll answers 204, and the sweep stays canceled.

#### Scenario: State move fails
- **WHEN** the store fails to apply the event dispatch or the event claim
- **THEN** the server releases the durable claim, gives no work, answers 204, and keeps the status of the last event that succeeded.

#### Scenario: Sweep takes no claim event
- **WHEN** a runner claims the operation of a sweep that is in matching, succeeded, failed, canceled or expired
- **THEN** the server gives no work, releases the claim and changes no status.

#### Scenario: Release moves the sweep back
- **WHEN** the runner releases a live claim of a running sweep
- **THEN** the server ends the durable claim, applies the event release after it, and the sweep is dispatched.

#### Scenario: Release with a lost claim
- **WHEN** a caller releases with a stale claim token or the token of another operation
- **THEN** the server answers 409 and applies no event.

#### Scenario: Release of a sweep that ended
- **WHEN** the runner releases a claim and the sweep is canceled or ended
- **THEN** the release succeeds and the sweep keeps its status.

### Requirement: sweep-report-auth

If a sweep report request lacks a valid session proof, an open session or ownership of the claim, then the server SHALL refuse the request.

#### Scenario: Runner key proof
- **WHEN** a caller uploads a report with a runner key proof and no session proof
- **THEN** the server answers 401 bad-proof and stores nothing.

#### Scenario: No open session
- **WHEN** a launcher uploads a report for a session that is not open
- **THEN** the server refuses the request and stores nothing.

### Requirement: bounded-sweep-report

While a sweep session uploads its report, the server SHALL enforce the bounds of the report and store the stream sealed with the per-operation scope `secret.NewScope(namespace, operation)`.

#### Scenario: Over-bound line refused
- **WHEN** the launcher uploads a line above 64 KiB, or a report above 1 GiB or 5,000,000 records
- **THEN** the report store returns the NEW port sentinel runner.ErrReportTooLarge, and the server answers 413 with the protocol error shape, drops the staged report and fails the sweep.

#### Scenario: Tag and scope limits
- **WHEN** a record has more than 50 tags, a key above 128 bytes or a value above 256 bytes, or the header has more than 1,000 scopes
- **THEN** the server refuses the report, drops the staged report and fails the sweep.

#### Scenario: Valid report stored encrypted
- **WHEN** the launcher uploads a bounded report under its sweep session
- **THEN** the server stores the stream sealed with the per-operation scope, under a blob key that the server builds for this attempt.

#### Scenario: Report sealed for one operation does not open as another
- **WHEN** a report that the server sealed for one sweep operation is opened with the scope of another operation
- **THEN** the open fails and returns no plain text.

#### Scenario: Open scope comes from the stored row
- **WHEN** the server opens a stored report
- **THEN** it builds the scope from the stored sweep row, and it never reads the namespace or the operation from the request.

#### Scenario: No scan store
- **WHEN** the server has no scan store and the launcher calls `PUT /runner/v1/session/sweep-report`
- **THEN** the server answers 404 with code `not-found`, the message "the server has no scan store; start it with --database set to a SQLite or PostgreSQL database" and the protocol error shape, and it stores nothing.

#### Scenario: Cut stream
- **WHEN** the connection drops before the end of the upload
- **THEN** the server deletes the staged blob and fails the sweep through `CompleteScan` with the event fail, or leaves the claim to lapse when the connection stays down.

#### Scenario: Second upload
- **WHEN** the launcher uploads a second report for the same sweep session
- **THEN** the server answers 409, deletes the blob of the second attempt and keeps the report that the sweep row names.

#### Scenario: Scope outside the target
- **WHEN** the header of the report names a scope that the target does not name
- **THEN** the server answers 400, drops the staged report and fails the sweep.

### Requirement: sweep-report-scope-from-row

The server SHALL build the sealing scope of a sweep report from the stored sweep row, and never from the request, on the open path and on the seal path.

#### Scenario: Request names another operation
- **WHEN** a request carries a namespace or an operation that differs from the stored sweep row
- **THEN** the server ignores the value of the request, and it uses the scope of the stored row.

### Requirement: valid-sweep-report-format

If a sweep report has no header line, a wrong format or version, or a malformed line, then the server SHALL refuse the report.

#### Scenario: No header
- **WHEN** the first line of the report is not a header
- **THEN** the server answers 400 and fails the sweep.

#### Scenario: Malformed line
- **WHEN** a record line is not valid JSON
- **THEN** the server answers 400, drops the staged report and fails the sweep.

#### Scenario: Incomplete scope
- **WHEN** the header marks a scope with complete false
- **THEN** the server accepts the report and closes no finding of that scope.

### Requirement: sweep-report-ends-sweep

When the launcher uploads the sweep report, the server SHALL write the encrypted blob first and then end the claim, advance the sweep and store the blob key in one database transaction. A sweep has no finish route.

#### Scenario: Upload ends the sweep
- **WHEN** the launcher uploads a complete bounded report under its open sweep session
- **THEN** the server answers 204, writes the blob, and in one transaction (`CompleteScan`) ends the claim, advances the sweep from running to matching and stores the key of the blob.

#### Scenario: Upload with a lost claim
- **WHEN** the launcher uploads a report after its claim expired
- **THEN** the server answers 409, deletes the blob that it wrote, and keeps the sweep state and an empty report key.

#### Scenario: No finish route
- **WHEN** a caller sends a finish request for a sweep session
- **THEN** the server answers 400 invalid ("a sweep has no finish") and changes nothing.

### Requirement: complete-scan-is-atomic

When the sweep store completes a sweep, the store SHALL end the durable claim, advance the sweep, store the report key and append the audit entry in one transaction, or change nothing.

#### Scenario: Uploaded
- **WHEN** `CompleteScan` runs with the event uploaded, a valid claim token of a running sweep and a valid report key
- **THEN** the sweep is in the status matching, `ScanReportKey` returns the key, the claim of the operation is ended as completed, and the entry is appended.

#### Scenario: Fail
- **WHEN** `CompleteScan` runs with the event fail and no key
- **THEN** the sweep is in the status failed, the claim of the operation is ended as failed, and `ScanReportKey` returns the empty string.

#### Scenario: Lost claim
- **WHEN** `CompleteScan` runs with a stale claim token or a token of another operation
- **THEN** the store returns `durable.ErrClaimLost` and the sweep, the claim and the key stay as they were.

#### Scenario: Invalid completion
- **WHEN** `CompleteScan` runs with an event other than uploaded and fail, an empty key for uploaded, a key for fail, or a key that is not a valid blob key
- **THEN** the store returns `ErrInvalidScan` and changes nothing.

#### Scenario: Wrong state
- **WHEN** `CompleteScan` runs for a sweep that is not running
- **THEN** the store returns `ErrTransition` and changes nothing.

#### Scenario: Fenced
- **WHEN** `CompleteScan` runs with the fence of another namespace or a stale fence
- **THEN** the store returns `namespace.ErrFenced` and changes nothing.

#### Scenario: Failure rolls back
- **WHEN** a step of the transaction fails after the claim check
- **THEN** the claim stays open, the sweep state stays, and the key stays empty.

### Requirement: sweep-denial-is-recorded

When the server refuses a sweep claim or a sweep report, the server SHALL write one denial entry to the audit log. The entry goes to the namespace of the sweep that detected the refusal.

#### Scenario: Denial under a stale own fence
- **WHEN** the denial entry cannot be written under the fence of the namespace of the sweep, because the store returns `namespace.ErrFenced` for a stale failover version
- **THEN** the server writes the entry to the installation scope of the audit log, and the entry names the namespace, the stale version and the refusal, the same as for a gone runner.

#### Scenario: Denial from a foreign fence
- **WHEN** a sweep refusal comes from the fence of another namespace
- **THEN** the server writes the denial entry to the namespace of the sweep that detected it, and writes nothing to the foreign namespace.

#### Scenario: Claim fails with an unknown error
- **WHEN** a sweep claim fails with an error that no sentinel matches
- **THEN** the server answers 500 and writes one denial entry with the reason `server-failure`. A refused claim keeps its 204.

### Requirement: sweep-purpose-on-team-pool

When a caller creates a pool of a namespace with the sweep purpose, the server SHALL apply the same rules as for the jobs purpose.

#### Scenario: Team pool with the sweep purpose accepted
- **WHEN** a caller with the grant to manage runner pools creates a pool of a namespace with the sweep purpose
- **THEN** the server stores the pool, and the pool list shows the purpose sweeps.

#### Scenario: No installation pool
- **WHEN** a caller creates a runner pool
- **THEN** the pool belongs to one namespace, whatever its purpose.

#### Scenario: Unknown purpose
- **WHEN** a caller creates a pool with a purpose that is not jobs or sweeps
- **THEN** the server answers 400 and stores no pool.

#### Scenario: Purpose change refused
- **WHEN** a caller updates a pool with a purpose that differs from the stored purpose
- **THEN** the server answers 409 and keeps the purpose.

#### Scenario: Sweep runner polls under the pool
- **WHEN** a runner that joined a pool of a namespace with the sweep purpose polls under /runner/v1
- **THEN** the server claims only sweep work of that pool, and the sweep work carries no job credential.

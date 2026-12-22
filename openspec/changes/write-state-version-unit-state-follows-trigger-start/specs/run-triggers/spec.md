## ADDED Requirements

### Requirement: Start follows plan on final version

Once automatic starts are safe, for each still-current final OpenTofu version the server SHALL start a plan job with source kind trigger for each eligible authorized follows trigger whose source is that unit and whose when is applied.

#### Scenario: OpenTofu apply starts follower plan
- **WHEN** unit A writes a final state version and unit B has a follows trigger on A
- **THEN** the server starts one plan job with source kind trigger for unit B.

#### Scenario: Plan without final version starts nothing
- **WHEN** an OpenTofu plan writes no final state version
- **THEN** the server starts no follower plan.

### Requirement: One run per version

When the same final version event arrives again, the server SHALL resume pending work without duplicating a job.

#### Scenario: Duplicate event
- **WHEN** the same event arrives a second time
- **THEN** the server starts no duplicate job.

### Requirement: Older version is refused

If a direct Dispatcher.Upstream call names a version older than the last final version of the unit, then the server SHALL return ErrVersionMismatch.

#### Scenario: Older version
- **WHEN** an event names an older version
- **THEN** the server returns ErrVersionMismatch and starts nothing.

### Requirement: Durable final version delivery

For OpenTofu the store SHALL commit the final version and its event
together and expand the event idempotently into one delivery per eligible
trigger at publication. Within a namespace the key SHALL be (trigger ID,
source unit ID, version ID). The following cases apply independently to
SQLite and PostgreSQL with a controlled store clock.

#### Scenario: Only a new final counts
- **WHEN** a locked upload is followed by another upload and release
- **THEN** only the released version has an event. Unlocked and forced final writes each emit once. A duplicate release, restore derivation, failed claim or rollback emits nothing.

#### Scenario: Atomic publication and expansion
- **WHEN** event insertion fails, or a worker crashes after publication, partway through expansion or after expansion commit
- **THEN** insertion failure rolls back finality and waiting job closure. Otherwise two workers recovering the event produce one complete set without resetting outcomes or adding later subscribers.

### Requirement: One durable outcome per follower

The worker SHALL dispatch one pending delivery at a time with the original
UpstreamKey and record attempts, next attempt and a safe error code.
Automatic starts SHALL remain blocked until the job and output paths
enforce the bound service and the store can check finality at job commit.

#### Scenario: Closed automatic path
- **WHEN** an enabled bound service passes lookup before the end-to-end checks exist
- **THEN** the dispatcher and job starter each independently refuse automatic starts with ErrRunAs. Neither uses the namespace service.

#### Scenario: Duplicate or expired claim
- **WHEN** two workers compete, a lease expires or a worker loses the job commit response
- **THEN** a stale claimant changes nothing. Recovery yields at most one plan and success audit, and started names that job. A conflicting key for another source or actor never counts as success.

#### Scenario: A denial cannot disappear in a successful batch
- **WHEN** one service is denied or an authorized follower lacks a jobs pool
- **THEN** only that delivery becomes refused with exactly one denied StartAction for its namespace, target, trigger and version with trigger.run-as-denied or runner.pool-required respectively. No job or success metadata is written for it. Other followers progress independently.

#### Scenario: A failed audit or outcome write
- **WHEN** either write fails independently, even if the outer dispatch error is nil
- **THEN** neither commits. The delivery remains pending with no job. Recovery records one denial in total and never retries a successful sibling.

### Requirement: Recovery and one administrator notice

On SQLite and PostgreSQL temporary failures SHALL keep retrying while
pending, every five minutes from the eighth failure onward. Only
independently proven corrupt scope, binding or identity evidence SHALL
permit parking. The server SHALL durably request one administrator notice
per delivery at failure eight or earlier parking.

#### Scenario: Recovery after an extended outage
- **WHEN** a dependency fails ten times and recovers
- **THEN** delays are 1, 2, 4, 8, 16, 32 and 64 seconds then 300 seconds each. No attempt runs early. The next due attempt starts one eligible plan without manual intervention. A newer final during the delay supersedes instead.

#### Scenario: Concurrent threshold and replay
- **WHEN** competing workers reconcile an expired eighth claim, lose the notice commit response or replay after 32 days
- **THEN** count the failure once and persist one notice per delivery, none for seven transient failures. Repeated failures, later parking and lease races add no notice.

#### Scenario: Notification failure
- **WHEN** the obligation write, outbox append or publication marker fails independently
- **THEN** no partial transition commits. Recovery retries the missing step, retains the original safe notice code even after a plan starts and produces one durable notice without duplicating a job or refusal audit.

#### Scenario: Corruption and authority
- **WHEN** independent evidence proves corruption before attempt eight
- **THEN** park pending and retain one notice obligation. With no trusted namespace send nothing. After reconciliation only authorized administrators receive verified trigger, source and version IDs and a safe code. A revoked recipient receives nothing. A failed lookup retries and a definitive denial commits with its audit, neither parks.

#### Scenario: Overdue gauge and authorized trigger read
- **WHEN** two workers observe one overdue delivery and the individual trigger GET is requested
- **THEN** one unlabeled gauge counts it once and drops it when claimed or resolved. An authorized reader sees attempts, next retry and safe last code. Namespace or target denial returns the same 404 as absence. Hidden source or replaced binding exposes no delivery fields. Denied cases perform zero delivery lookups and leak no canaries.

### Requirement: Identity and supersession during retry

Every retry SHALL revalidate current scope, identity, authority and finality before dispatch and at commit.

#### Scenario: Hostile evidence or changed authority
- **WHEN** one restored field mismatches the event, namespace, owner, claim or binding, a version is malformed, a trigger is recreated or rebound, or the service loses access
- **THEN** no protected lookup follows a known denial, no foreign row changes and no job starts. Untrusted evidence cannot select an audit scope. No supplied canary appears in errors, logs or audit metadata.

#### Scenario: A newer final wins
- **WHEN** a newer version commits before expansion, during checks or just before job commit
- **THEN** older pending deliveries become superseded with the newer version ID. Replays never backfill them. Previously committed starts stand. A failed final read alone cannot supersede anything.

### Requirement: Manual fire stays separate

The fire route SHALL retain the manual caller and key and SHALL leave automatic deliveries unchanged.

#### Scenario: Manual fire during recovery
- **WHEN** a caller fires one trigger while a delivery is pending
- **THEN** the request neither acknowledges that delivery nor fires its siblings.

### Requirement: Current authority on output reads

An automatic plan SHALL read only under its bound service's current grants and the producer sharing rule. Manual checks remain separate.

#### Scenario: Missing service or stale claim
- **WHEN** the binding or claim no longer matches or the service lacks access
- **THEN** deny the read with the hidden 404 and audit once.

#### Scenario: Cause of a refusal
- **WHEN** the server denies a read by a trigger job
- **THEN** the audit entry names one safe cause class for the failed identity, grant or dependency check without exposing the supplied subject.

### Requirement: Version ID charset

When an upstream event carries a version ID, the server SHALL accept only the bytes a-z, A-Z, 0-9, dash, underscore and dot.

#### Scenario: Hostile version ID
- **WHEN** an event carries another byte
- **THEN** the server rejects the event and starts no plan.

### Requirement: Declared follower edge

When a follows trigger exists, the server SHALL expose a declared dependency edge from the source unit to the follower unit.

#### Scenario: Graph shows edge
- **WHEN** unit B has a follows trigger on A
- **THEN** the graph shows a declared edge and a normal delete of A is refused.

#### Scenario: Forced delete
- **WHEN** a caller forces the delete of A
- **THEN** the server deletes A.

### Requirement: Invalid row

If a stored follows trigger row fails validation, then the server SHALL start no plan for that row.

#### Scenario: Row fails validation
- **WHEN** a stored row no longer validates
- **THEN** the server starts no plan for it.

### Requirement: Refuse a hand fire without a runner pool

When an authorized caller fires one trigger through the trigger fire route in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL start no job and mark no version as processed.

#### Scenario: No runner pool refused
- **WHEN** an authorized caller fires one trigger in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `run-triggers`, and starts no job and marks no version as processed.

### Requirement: Follows start without a runner pool

When an authorized automatic start reaches the pool check and the namespace of a follower has no runner pool with the purpose `jobs`, the server SHALL start no plan for that follower and SHALL write an audit entry with the code `runner.pool-required`.

#### Scenario: No runner pool when due
- **WHEN** the last runner pool for jobs of the namespace of a follower was deleted and its source records a final state version
- **THEN** the server starts no job, writes an audit entry with the code `runner.pool-required`, and names the follows trigger and the version in the audit entry.

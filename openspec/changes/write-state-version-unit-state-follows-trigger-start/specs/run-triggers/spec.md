## ADDED Requirements

### Requirement: Start follows plan on final version

When the server records a final state version of a source unit of OpenTofu, the server SHALL start one plan job with source kind trigger for each valid enabled follows trigger whose source is that unit and whose when is applied. The plan SHALL run as the run-as principal of the trigger.

#### Scenario: OpenTofu apply starts follower plan
- **WHEN** unit A writes a final state version and unit B has a follows trigger on A
- **THEN** the server starts one plan job with source kind trigger for unit B.

#### Scenario: Plan without final version starts nothing
- **WHEN** an OpenTofu plan writes no final state version
- **THEN** the server starts no follower plan.

#### Scenario: Automatic starts are closed
- **WHEN** the server cannot yet enforce the run-as principal in the job and in the output read
- **THEN** the dispatcher and the job starter each refuse an automatic follows start, and a state write stores no delivery.

### Requirement: One run per version

When the same final version is published again, the server SHALL start no new job, also after the idempotency key of the first job ended.

#### Scenario: Duplicate event
- **WHEN** the same version is published a second time
- **THEN** the server starts no new job.

#### Scenario: Duplicate after the key ended
- **WHEN** the same version is published again 25 hours after its job
- **THEN** the server starts no new job.

### Requirement: Older version is refused

If an event or a delivery names a version older than the last final version of the source, then the server SHALL start no plan for it. While `Dispatcher.Upstream` exists, it SHALL return ErrVersionMismatch for that version.

#### Scenario: Older version
- **WHEN** an event names an older version
- **THEN** the server returns ErrVersionMismatch and starts nothing.

#### Scenario: Only a claimed delivery starts a plan
- **WHEN** a caller asks the job starter for an automatic start of a follows trigger without a claimed delivery, or for a schedule or forge trigger
- **THEN** the job starter refuses it and stores no job.

### Requirement: Delivery stored with the state version

The server SHALL store a final state version and one pending delivery for each enabled follower within the publication byte budget in one transaction. Both stores SHALL apply the same combined key bound in design.md, “Publication byte budget”, before insertion. For keys over that bound the server SHALL store one skip record of the source, atomically with the version and other deliveries, and SHALL report it in the audit log through the shared denial limiter.

#### Scenario: Write without a lock
- **WHEN** a client writes a final version with no lock on the unit
- **THEN** each enabled follower within the bound has one pending delivery for that version.

#### Scenario: Upload under a lock
- **WHEN** a client uploads two versions under one lock and releases the lock
- **THEN** only the last version has deliveries, and they appear with the release.

#### Scenario: Forced release
- **WHEN** a person forces the release of the lock and the release makes a version final
- **THEN** that version has the deliveries.

#### Scenario: Nobody follows
- **WHEN** a unit with no enabled follower gets a final version
- **THEN** the server stores no delivery.

#### Scenario: Transaction rolls back
- **WHEN** the transaction of the state write fails after the insert of the deliveries
- **THEN** the store holds neither the version as final nor a delivery.

#### Scenario: Corrupt follower
- **WHEN** one of three follower rows is corrupt but its key fits the bound
- **THEN** all three deliveries commit with the version, the first try of the corrupt delivery ends in refusal with one audit entry, and the other two followers can start.

#### Scenario: Delivery key exceeds the publication bound
- **WHEN** one of three enabled followers has a key over the bound
- **THEN** the version and the other two deliveries commit with one skip record of count 1
- **AND** the worker appends one denied audit entry with the reason `trigger.delivery-key-too-wide`, the source unit, the version and the count, with no follower data
- **AND** the skipped follower has no delivery, job or dispatch
- **AND** repeating the publication changes neither the count nor the deliveries.

#### Scenario: Skips of several versions before a report
- **WHEN** two versions of one source skip a follower before the worker reports the first, or within one window of the limiter after a report
- **THEN** the next audit entry names the last version, its count and the number of publications since the last entry.

#### Scenario: Report of a skip fails
- **WHEN** the store cannot append the audit entry
- **THEN** the record stays unreported and the next round reports it once.

#### Scenario: Skip record in a backup
- **WHEN** a backup with an unreported skip record and no damaged trigger is restored
- **THEN** the worker reports that record and starts no follower for the restored version.

#### Scenario: Source goes before the report
- **WHEN** a person deletes or moves a source with an unreported skip record
- **THEN** the same transaction appends the audit entry and deletes the record.

#### Scenario: Skip record fails
- **WHEN** the store cannot record a skip
- **THEN** the transaction rolls back the final version, delivery changes and skip record together.

### Requirement: Newer version wins

When a newer final version is published, the server SHALL end each older pending delivery of the source as superseded and SHALL name the newer version in it.

#### Scenario: Newer version while a delivery waits
- **WHEN** a newer version is published while an older delivery waits
- **THEN** the older delivery is superseded and only the newer version starts a plan.

#### Scenario: Newer version before the commit of the job
- **WHEN** a newer version is published after the checks of a try and before its commit
- **THEN** the server stores no job for the older version.

### Requirement: Original lease for an automatic start

For each automatic try the store SHALL issue an opaque receipt in the delivery reference only after the claim commits. It SHALL retain the original store claim time and full claimed row. The server SHALL reject invalid proof before protected lookups. It SHALL record each missing or foreign receipt as a denial through the shared denial limiter. At job creation it SHALL check the current fence, identity and grants and check the original claim against the locked row and fresh store time before any write or replay success. No caller can supply, derive or renew the claim time.

#### Scenario: Lost claim
- **WHEN** the receipt is valid, but a row field differs, the row is gone, or the clock is before the claim or at least 60 seconds after it
- **THEN** the worker gets only a lost claim, even with no successor or with a matching job key. It gets no job information and causes no write, dispatch or audit entry.

#### Scenario: No valid receipt
- **WHEN** the receipt is missing, has another type or claim time, or comes from another store
- **THEN** the server refuses the call and records the denial with the reason `trigger.delivery-proof`. Later identical refusals raise the count of the limiter. The entry names the namespace of the fence and nothing from the try. No delivery or job changes.

#### Scenario: Publication expires during the lease
- **WHEN** the publication reaches 24 hours with the original claim still live
- **THEN** only an expiry with its audit entry can commit. If the lease has also ended, claim loss takes precedence and the next due selection records expiry without a new try.

#### Scenario: Fire by hand
- **WHEN** an authorized person fires a version by hand
- **THEN** the server uses the person and version checks without a claim. A worker cannot select this path by omitting the receipt.

### Requirement: Refuse a corrupt delivery at selection

Within the claim transaction the store SHALL validate the locked due pending row of the fenced namespace before any lookup of its trigger, principal, units or jobs. For malformed stored data it SHALL refuse only that row and append one denied audit entry atomically.

#### Scenario: Bad row before a valid follower
- **WHEN** the oldest due row has a malformed ID or schedule
- **THEN** the store records one refusal and one denial with `trigger.delivery-corrupt`, and the fence namespace. The entry names the trigger ID and the version ID when each one is valid. It lists the parts that the store could not read, without their bytes. When the trigger ID names a valid follows trigger of the namespace that matches the row, the entry names its last saver as the configurer, and its run-as principal as the actor when that is an enabled service principal. Else the actor is `system`. The store returns no try, does no lookup other than of this trigger and principal, and creates no job or dispatch. The next round can take the next row.

#### Scenario: Backup after a refusal
- **WHEN** a namespace holds a damaged delivery with any outcome and a backup runs
- **THEN** the backup leaves out that delivery, records the count in its manifest, and restores without an error.

#### Scenario: Fire after a refusal of a damaged row
- **WHEN** a person fires the version of a delivery that was refused as damaged
- **THEN** the server writes each column of the row again, except its key, and a later backup restores it.

#### Scenario: Due time far in the future
- **WHEN** a pending delivery has a next try more than 61 minutes after the clock of the store
- **THEN** the delivery is due at once. The store claims it when the row is valid and refuses it when the row is damaged.

#### Scenario: Failed selection or refusal
- **WHEN** the fence is stale, the row is outside the selection, a read fails or the update or audit append fails
- **THEN** no refusal or audit entry commits and the store issues no receipt. A retry after a lost commit response skips a row already refused.

### Requirement: One outcome with one record

The server SHALL store the outcome of a delivery, its audit entry and, for a start, its job in one transaction. The entry SHALL name the last saver of the trigger as the configurer by its stable ID, except for a missing or corrupt trigger, a corrupt delivery that matches no valid trigger, or a restore. A superseded delivery has no audit entry: its row names the newer version.

#### Scenario: Two workers
- **WHEN** two workers try the same delivery, or a worker continues after another one took its claim
- **THEN** the server starts one plan and writes one audit entry.

#### Scenario: Lost answer of the commit
- **WHEN** the worker loses the answer of the commit of a start
- **THEN** the next claim starts no second plan.

#### Scenario: Failed audit write
- **WHEN** the write of the audit entry of a refusal fails
- **THEN** the delivery stays pending, and after the recovery there is one entry in total.

### Requirement: A rule ends the delivery

When a rule refuses the plan of one follower, the server SHALL end that delivery as refused with the reason code and one audit entry, and SHALL continue with the other followers.

#### Scenario: One refusal
- **WHEN** the job service refuses one of two followers
- **THEN** the server stores the reason on that delivery and starts the other follower.

#### Scenario: Freeze
- **WHEN** a change freeze is active in the namespace and the source gets a final version
- **THEN** the follower plan starts, because a plan changes nothing.

#### Scenario: Policy
- **WHEN** a policy denies the plan
- **THEN** the delivery is refused with `job.policy-denied` and one denied audit entry.

#### Scenario: Missing grant
- **WHEN** the run-as principal is missing or disabled, or holds no grant for the start on the target or for `unit:read` on the source
- **THEN** the delivery is refused with `trigger.run-as-denied` and one denied audit entry.

#### Scenario: Corrupt delivery
- **WHEN** a due delivery row of the namespace holds a malformed ID, schedule or history
- **THEN** the server starts no job, ends the row as refused with one entry that says which parts it could not read, and tries the next delivery.

#### Scenario: Delivery with another target
- **WHEN** a delivery row names a valid target, source or run-as principal that is not the one of the trigger
- **THEN** the server starts no job and ends the row as canceled with `trigger-changed` and one audit entry.

#### Scenario: Delivery of another namespace
- **WHEN** a delivery row names another namespace than the fence
- **THEN** the server does not select the row, does not change it and starts no job for it.

### Requirement: An outage and a full job limit wait

While an outage or a full limit of open jobs stops a delivery, the server SHALL try again 1, 5, 15 and 60 minutes after each failure and then each 60 minutes. The server SHALL end the delivery as expired 24 hours after the publication.

#### Scenario: Recovery
- **WHEN** a dependency fails three times and then works
- **THEN** no try runs early, the fourth try starts one plan, and no failed try has a denied audit entry.

#### Scenario: Failed read is not a refusal
- **WHEN** the read of the gates, the trigger, the run-as principal, a grant, a unit or the freezes fails one time
- **THEN** the delivery stays pending with the reason `unavailable`, there is no denied audit entry, and a later try starts the plan.

#### Scenario: Maximum age
- **WHEN** the dependency fails for 24 hours
- **THEN** the delivery is expired with the code of the last try, there is one audit entry, and no later try runs.

#### Scenario: Full job limit
- **WHEN** the namespace has the most open jobs that it can have and one of them ends before the next try
- **THEN** the trigger shows `pending` with the reason `job.limit` and the limit, the next try starts one plan, and there is no denied audit entry.

#### Scenario: Job limit stays full
- **WHEN** the limit is full for 24 hours after the publication
- **THEN** the delivery is expired with the reason `job.limit` and one audit entry.

#### Scenario: Worker stops
- **WHEN** a worker stops after its claim
- **THEN** another worker takes the delivery when its claim and its wait end.

### Requirement: Fair tries between namespaces

The server SHALL take at most one due delivery from each namespace in one round.

#### Scenario: Full backlog
- **WHEN** one namespace has 1000 due deliveries and another namespace has one
- **THEN** the one delivery gets its try in the first or the second round.

### Requirement: Only a relevant change cancels

When a save changes the source, the run-as principal or enabled of a trigger, the server SHALL cancel its pending delivery, SHALL write one audit entry with the reason and SHALL give the count in the answer. The server SHALL keep the delivery for any other save.

#### Scenario: Another run-as principal
- **WHEN** a person saves another run-as principal while a delivery waits
- **THEN** the answer has `canceledDeliveries` 1, and the entry names the person and `trigger-changed`.

#### Scenario: Trigger switched off and on
- **WHEN** a person switches the trigger off and on again while a delivery waits
- **THEN** the delivery stays canceled.

#### Scenario: Save with no relevant change
- **WHEN** another person saves the same source, run-as principal and enabled
- **THEN** the answer has `canceledDeliveries` 0 and the delivery stays pending.

#### Scenario: Save during a publication
- **WHEN** a save commits while a publication reads the old values
- **THEN** the first try cancels the delivery and starts no job.

#### Scenario: Deleted trigger
- **WHEN** a person deletes the trigger
- **THEN** its pending delivery is canceled with `trigger-gone`.

#### Scenario: Deleted unit
- **WHEN** a person deletes the target, or forces the delete of the source
- **THEN** the pending deliveries are canceled with `unit-gone`.

### Requirement: Refire after a missed event

When an authorized caller fires one trigger with a version, the server SHALL start one plan of that trigger as the caller if the version is the last final version of the source and the trigger did not process it. The server SHALL NOT replay a version on its own.

#### Scenario: Refire of unfired version
- **WHEN** a caller fires a version whose delivery is refused, canceled, expired or missing
- **THEN** the server starts one plan for that trigger, and the delivery names the job.

#### Scenario: Version already processed
- **WHEN** a caller fires a version whose delivery is started, and the fire is not a retry
- **THEN** the server answers 409 `trigger.version-processed` with the job and starts nothing.

#### Scenario: Two people fire at once
- **WHEN** two people fire the same version of one trigger at the same time
- **THEN** one plan starts, and the other person gets 409 `trigger.version-processed` with the job.

#### Scenario: Newer version before the commit of a fire
- **WHEN** a newer version is published after the checks of a fire and before its commit
- **THEN** the server answers 409 `trigger.version-mismatch` and starts nothing.

#### Scenario: Retry of a fire
- **WHEN** a caller repeats a fire with the same `Idempotency-Key`, or one person fires the same version two times in one minute
- **THEN** the server answers with the first job and starts nothing.

#### Scenario: Another version in the same minute
- **WHEN** one person fires the trigger without a version, or with the version that was then the last one, and in the same minute with a newer final version
- **THEN** the second fire starts its own job, and the delivery names that job.

#### Scenario: One key for two versions
- **WHEN** a caller sends the same `Idempotency-Key` with another version
- **THEN** the server answers with the key conflict of the job service, and no delivery changes.

#### Scenario: Delivery still pending
- **WHEN** a caller fires a version whose delivery is pending
- **THEN** the server answers 409 `trigger.delivery-pending` with the time of the next try and starts nothing.

#### Scenario: Not the last version
- **WHEN** a caller fires an older or unknown version
- **THEN** the server answers 409 `trigger.version-mismatch` and starts nothing.

#### Scenario: Source not readable
- **WHEN** a caller without `unit:read` on the source fires a version
- **THEN** the server answers 404, reads no delivery and writes one denied audit entry.

#### Scenario: Fire without a version
- **WHEN** a caller fires the trigger without a version while a delivery waits
- **THEN** the server starts the plan as the caller, and the delivery does not change.

### Requirement: Old deliveries go

The server SHALL keep a started delivery as long as its job, the newest delivery of each trigger that exists, and each other ended delivery for at least 30 days. Each publication SHALL delete older rows of its namespace: at most 100, or the number of rows that it writes when that is more.

#### Scenario: Row past its time
- **WHEN** a source gets a final version and a deleted trigger of the namespace has a refused delivery that ended 31 days ago
- **THEN** the server deletes that row and keeps its audit entry.

#### Scenario: Rows that stay
- **WHEN** a started delivery and the newest delivery of a trigger ended 31 days ago
- **THEN** both rows stay.

### Requirement: Visible delivery

The server SHALL show the newest delivery of a follows trigger on the trigger read route to a caller that can read both units.

#### Scenario: Reader of both units
- **WHEN** a caller with `unit:read` on the target and on the source reads the trigger
- **THEN** the answer has the version, the state, the reason, the number of tries and the time of the next try or of the end.

#### Scenario: Reader of the target only
- **WHEN** the caller cannot read the source
- **THEN** the answer has `deliveryHidden` and no field of the delivery, and the server reads no delivery.

### Requirement: One notification for each outage

When the deliveries of a trigger fail for 20 minutes or a delivery expires, the server SHALL append one notification for that trigger and outage. The server SHALL send none after the recovery.

#### Scenario: Long outage
- **WHEN** an outage lasts 24 hours and the source gets 10 new versions in that time
- **THEN** there is one notification of the type `trigger.delivery-delayed`.

#### Scenario: Short outage
- **WHEN** the dependency works again after 5 minutes
- **THEN** there is no notification.

#### Scenario: Reader without the source
- **WHEN** a subscription has a creator who cannot read the source
- **THEN** the subscription gets no notification, and the text of the notification does not name the source.

### Requirement: Restore starts no follower

After the restore of a backup the server SHALL start no follower for a version that came from the backup, unless a person fires it.

#### Scenario: Release after a restore
- **WHEN** a restore ends and a release makes the restored version final again
- **THEN** no follower starts, also when the delivery row of that version is gone.

#### Scenario: Pending delivery in a backup
- **WHEN** the backup holds a pending delivery
- **THEN** the restore cancels it with the reason `restored` and an audit entry of the namespace holds the count.

#### Scenario: Fire after a restore
- **WHEN** a person fires the restored version and its delivery is not started
- **THEN** the server starts one plan as the caller.

#### Scenario: First new version after a restore
- **WHEN** the source gets a new final version after the restore
- **THEN** each valid enabled follower starts one plan.

### Requirement: Read check of a trigger plan

While a plan that a person started through a trigger reads a source output, the server SHALL allow the read only when the current grants of the caller and of the last saver hold unit:read-outputs on the source. While a plan that a follows trigger started on its own reads a source output, the server SHALL use only the current grants of the run-as principal of the trigger. The server SHALL refuse the read of another unit by an automatic plan unless a delivery proves that the worker started this job for this trigger, producer, unit and run-as principal, and the job has a live claim. A delivery that a person fired, and a restored delivery, SHALL prove nothing.

#### Scenario: Automatic plan
- **WHEN** the token of an automatic plan asks for a shared output of another unit, a delivery proves the start, the claim of the job is live, and the trigger, the run-as principal, its grants and the sharing rule all match
- **THEN** the server returns the output.

#### Scenario: Automatic plan without a proof of the start
- **WHEN** all of these match, but the delivery is missing, was fired by a person, came from a restore, or names another source, unit, principal or job
- **THEN** the server answers as for an unknown unit (404), returns no output and writes one denied audit entry.

#### Scenario: Missing saver
- **WHEN** a person started the plan and the last saver is missing, deleted or disabled
- **THEN** the server denies the read and writes an audit entry.

#### Scenario: Secret output
- **WHEN** the plan reads a secret output and the saver lacks unit:read-secrets
- **THEN** the server denies the read.

#### Scenario: Service job without a trigger
- **WHEN** a job that the namespace service started, for example a schedule or forge job, has no trigger reference and reads a shared output of another unit
- **THEN** the server denies the read as an unknown producer (404) and writes an audit entry that names the cause class.

#### Scenario: Cause of a refusal
- **WHEN** the server denies a read by a trigger job
- **THEN** the audit entry names one cause class: no valid trigger start, trigger gone, saver gone, run-as principal refused, grant missing, or a check that could not complete. It never names the saver, or a run-as principal that is not the starter of the job.

### Requirement: Version ID charset

When an upstream event, a delivery or a fire by hand carries a version ID, the server SHALL accept only the bytes a-z, A-Z, 0-9, dash, underscore and dot.

#### Scenario: Hostile version ID
- **WHEN** an event, a delivery or a fire carries another byte
- **THEN** the server rejects it and starts no plan.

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

When an authorized caller fires a trigger through the trigger fire route in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL start no job and mark no version as processed.

#### Scenario: No runner pool refused
- **WHEN** an authorized caller fires a trigger in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `run-triggers`, and starts no job and marks no version as processed.

### Requirement: Follows start without a runner pool

When the server records a final state version of a source unit and the namespace of a follower has no runner pool with the purpose `jobs`, the server SHALL start no plan for that follower and SHALL write an audit entry with the code `runner.pool-required`.

#### Scenario: No runner pool when due
- **WHEN** the last runner pool for jobs of the namespace of a follower was deleted and its source records a final state version
- **THEN** the server starts no job, writes an audit entry with the code `runner.pool-required`, and names the follows trigger and the version in the audit entry.

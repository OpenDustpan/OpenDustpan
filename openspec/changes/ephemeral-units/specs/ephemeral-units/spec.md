## ADDED Requirements

### Requirement: NewLifetime stores expiry

When a Developer requests an ephemeral unit from a blueprint, the server SHALL store its expiry time normalized to Unix milliseconds.

#### Scenario: Valid time to live
- **WHEN** a Developer requests a unit from a blueprint with a time to live inside the namespace maximum and an `afterDestroy` value
- **THEN** the server stores the expiry and returns it in the unit read.

#### Scenario: Missing time to live
- **WHEN** a Developer requests an ephemeral unit without a time to live
- **THEN** the server refuses the request with 422 time-to-live required.

#### Scenario: Past expiry refused
- **WHEN** a Developer requests an ephemeral unit with an expiry time in the past
- **THEN** the server refuses the request with 422 time-to-live in past.

#### Scenario: Zero time to live refused
- **WHEN** a Developer requests an ephemeral unit with zero or negative time to live
- **THEN** the server refuses the request with 422 time-to-live required.

#### Scenario: Missing afterDestroy refused
- **WHEN** a Developer requests an ephemeral unit without `afterDestroy`, or with a value other than `keep` or `delete`
- **THEN** the server refuses the request with 422 after-destroy required, names the field and both values, and stores nothing.

#### Scenario: No default for afterDestroy
- **WHEN** neither the request nor the blueprint gives `afterDestroy`
- **THEN** the server refuses the request with 422 after-destroy required and does not pick a value.

#### Scenario: Blueprint value of afterDestroy is explicit and shown
- **WHEN** a Developer requests an ephemeral unit without `afterDestroy` from a blueprint whose author set `afterDestroy` to `keep` or `delete`
- **THEN** the server copies that value onto the unit, and the unit read shows the value with the source `blueprint`.

#### Scenario: Request value of afterDestroy replaces the blueprint value
- **WHEN** a Developer requests an ephemeral unit with `afterDestroy` from a blueprint that also sets `afterDestroy`
- **THEN** the server stores the request value, and the unit read shows it with the source `request`.

#### Scenario: Blueprint without a value and create without a value refused
- **WHEN** a Developer requests an ephemeral unit without `afterDestroy` from a blueprint that has no `afterDestroy`
- **THEN** the server refuses the request with 422 after-destroy required and stores nothing.

#### Scenario: Blueprint save with an unknown afterDestroy refused
- **WHEN** a blueprint author saves a blueprint with an `afterDestroy` value other than `keep` or `delete`
- **THEN** the server refuses the save with 422 and stores nothing.

#### Scenario: Absent blueprint value stays absent
- **WHEN** a blueprint author saves a blueprint without `afterDestroy`, and the blueprint is read or copied into a new version
- **THEN** the store, the read and the copy hold no `afterDestroy` value, and the audit entry of the save names its author.

#### Scenario: Change through the settings route
- **WHEN** a principal changes `afterDestroy` of a unit through PUT /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/settings
- **THEN** the server stores the new value with the source `request` and writes an audit entry with the old and the new value.

#### Scenario: Reset of the unit settings keeps afterDestroy
- **WHEN** a principal sends DELETE /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/settings for an ephemeral unit
- **THEN** the server keeps the stored `afterDestroy` value and its source, because `afterDestroy` has no built-in default, and does not clear or reset them.

#### Scenario: Blueprint change does not change existing units
- **WHEN** a blueprint author changes `afterDestroy` of a blueprint
- **THEN** the `afterDestroy` value and source of each existing unit from that blueprint stay the same.

#### Scenario: Expiry stored normalized
- **WHEN** a Developer requests an ephemeral unit with a valid time to live
- **THEN** the unit read returns the expiry as Unix milliseconds.

### Requirement: MarkWarned marks warning

When an ephemeral unit reaches 24 hours before expiry, the server SHALL send one warning with an idempotency key to the webhook sink of the namespace.

#### Scenario: Warning sent
- **WHEN** an ephemeral unit reaches 24 hours before expiry
- **THEN** the server sends one warning with unit ID, expiry time, extend next step, and review request next step to the webhook sink before expiry.

#### Scenario: Warning sent once with retry
- **WHEN** the webhook sink is down at the first warning time
- **THEN** the server retries until sink accept and the sink dedupes by idempotency key so the unit notifies once.

#### Scenario: Short TTL warns at create
- **WHEN** a unit is created with a time to live below 24 hours
- **THEN** the server sends the warning at once with the same idempotency key.

#### Scenario: Maximum of 1 hour warns at create
- **WHEN** a unit is created in a namespace whose `ephemeralTimeToLive` is 1 hour, which is shorter than the 24 hour warning time
- **THEN** the server sends the warning at create, once, with the idempotency key of the unit ID and the expiry time.

#### Scenario: Warning resets on extend
- **WHEN** a principal extends an ephemeral unit before the destroy job is created
- **THEN** the server clears the warned flag and sends one new warning with the new key for the new expiry.

### Requirement: Warning payload

When the server builds an expiry warning, the server SHALL include the unit ID, the expiry time, the extend next step and the review request next step.

#### Scenario: BuildWarning payload
- **WHEN** the server builds the warning of an ephemeral unit
- **THEN** the warning holds the unit ID, the expiry time, the extend next step and the review request next step.

### Requirement: Destroy at expiry

When an ephemeral unit reaches its expiry time, the server SHALL create a destroy job on a runner in the same transaction as the expiry state change.

#### Scenario: Destroy runs
- **WHEN** an ephemeral unit reaches its expiry time and no approval rule blocks it
- **THEN** the server starts a destroy job on a runner.

#### Scenario: afterDestroy delete removes the unit
- **WHEN** the destroy at expiry of a unit with `afterDestroy` `delete` succeeds
- **THEN** the server soft deletes the unit, and the unit leaves the unit list.

#### Scenario: afterDestroy keep keeps the unit
- **WHEN** the destroy at expiry of a unit with `afterDestroy` `keep` succeeds
- **THEN** the unit stays in the unit list with an empty state, and the server clears its expiry.

#### Scenario: Kept unit is an ordinary unit
- **WHEN** a principal starts an apply on a unit that `afterDestroy` `keep` kept after its expiry
- **THEN** the server checks the normal apply action on the unit, as for any other unit, and the unit gets no new expiry, no warning and no destroy at expiry.

#### Scenario: Destroy waits
- **WHEN** an ephemeral unit with an approval rule reaches its expiry time
- **THEN** the server holds the destroy in approval wait until the review request approves it and the destroy never self approves.

#### Scenario: Destroy action held returns 409
- **WHEN** a caller starts a destroy that an approval rule holds
- **THEN** the destroy action returns 409 approval wait with the review request and the next step.

#### Scenario: Destroy unclaimed or failed
- **WHEN** no runner claims the destroy job or the destroy job fails
- **THEN** the unit stays past expiry with state expiry-expired and the failed or unclaimed job visible in the unit read.

#### Scenario: Failed destroy retries bounded
- **WHEN** the destroy job of an expired unit fails
- **THEN** the server retries at most 5 times with backoff and then marks expiry-failed with an alert.

#### Scenario: Hand deleted unit skips destroy
- **WHEN** an ephemeral unit is already deleted by hand at expiry time
- **THEN** the server records expiry-complete with no new job.

#### Scenario: Restart mid destroy resumes
- **WHEN** the server restarts in the middle of a destroy at expiry
- **THEN** the server resumes the destroy job from stored state with no second job.

#### Scenario: Past expiry at start
- **WHEN** the server starts with a unit already past expiry
- **THEN** the server marks the unit expiry-expired and starts the destroy job path.

#### Scenario: Tool CLI sees gone unit
- **WHEN** the destroy at expiry of a unit with `afterDestroy` `delete` completes
- **THEN** the Pulumi CLI and OpenTofu receive not found for the unit state.

### Requirement: Review request holds waiting destroy

Where a destroy waits for approval, the server SHALL hold the destroy until the review request of the unit approves it.

#### Scenario: Review approval releases
- **WHEN** the review request of the expired unit is approved by a principal other than the requester
- **THEN** the server releases the destroy to a runner.

#### Scenario: Non approver refused
- **WHEN** a principal without the approve grant acts on the review request
- **THEN** the server refuses with 403 and names the review request approve command.

#### Scenario: Self approval refused
- **WHEN** the requester of the unit approves the waiting destroy
- **THEN** the server refuses with 403 self approval denied and writes a denial audit entry.

#### Scenario: Cancel waiting destroy
- **WHEN** a principal with manage on the unit cancels the waiting destroy
- **THEN** the server cancels the waiting destroy and marks the unit expiry-cancelled.

#### Scenario: Extend during wait cancels destroy
- **WHEN** a principal with manage on the unit extends a unit in approval wait before job create
- **THEN** the server cancels the waiting destroy and applies the new expiry time inside the namespace maximum from create plus one 7 day extension.

#### Scenario: Waiting destroy reminds
- **WHEN** a destroy waits for approval past 24 hours
- **THEN** the server sends a reminder every 24 hours and the unit read returns 200 with waiting state.

### Requirement: Extend time to live

When a principal with the manage action on the unit extends the time to live inside the namespace maximum from create plus one 7 day extension, the server SHALL store the new expiry time.

#### Scenario: Extend within maximum
- **WHEN** a principal with manage on the unit extends inside the namespace maximum from create plus one 7 day extension
- **THEN** the server stores the new expiry time and returns it in the unit read.

#### Scenario: Extend past maximum refused
- **WHEN** a principal with manage on the unit extends past the namespace maximum from create plus one 7 day extension
- **THEN** the server refuses the request with 422 time-to-live past maximum.

#### Scenario: Maximum holds for administrators
- **WHEN** a principal with every grant of the namespace, or an installation administrator, creates or extends a unit past the namespace maximum
- **THEN** the server refuses the request with 422 time-to-live past maximum, as for every other principal.

#### Scenario: Extend during destroy refused
- **WHEN** a principal extends a unit past expiry with a destroy job already created
- **THEN** the server refuses the request with 409 destroy in progress.

#### Scenario: Remove expiry
- **WHEN** a principal with manage on the unit removes expiry before the destroy job is created
- **THEN** the server clears the expiry and marks the unit non-ephemeral.

### Requirement: Namespace maximum time to live

The namespace setting `ephemeralTimeToLive` SHALL be the maximum time to live of each ephemeral unit in the namespace, for every principal. A change of the setting SHALL write its own audit entry.

#### Scenario: Effective maximum shown
- **WHEN** a principal reads the unit defaults of a namespace that has not set `ephemeralTimeToLive`
- **THEN** the answer shows the effective value 2592000000 (30 days) and that it is the default.

#### Scenario: Administrator raises the maximum with an audit entry
- **WHEN** an administrator raises `ephemeralTimeToLive` of the namespace
- **THEN** the server stores the new maximum and writes one audit entry with the actor, the old value and the new value.

#### Scenario: Maximum change refused when the audit write fails
- **WHEN** the audit entry of a change of `ephemeralTimeToLive` cannot be written
- **THEN** the server refuses the change, and the setting keeps its old value.

#### Scenario: Lower maximum keeps the existing expiry
- **WHEN** an administrator lowers `ephemeralTimeToLive` of a namespace that has an ephemeral unit with an expiry past the new maximum
- **THEN** the unit keeps its stored expiry, the new maximum applies only to new units and to extensions, and the API shows both values: the expiry in the unit read and the new maximum in the unit defaults read.

#### Scenario: Maximum out of range refused
- **WHEN** a principal sets `ephemeralTimeToLive` below 1 hour or above 365 days
- **THEN** the server refuses the change with 422 and names the range.

### Requirement: Unit list shows expiry

When a principal lists units, the server SHALL return the expiry time of each ephemeral unit.

#### Scenario: List shows expiry
- **WHEN** a principal lists units in the namespace
- **THEN** each ephemeral unit entry carries its expiry time in Unix milliseconds.

### Requirement: Expiry fields stored

Where an ephemeral unit exists, the server SHALL store its expiry fields, `afterDestroy` value, origin and state by the stable ID of the unit.

#### Scenario: Fields persist
- **WHEN** an ephemeral unit is created and extended
- **THEN** the store holds expiry time, warned flag, extension count, `afterDestroy` value, origin kind, origin ID and state with the stable ID of the unit.

### Requirement: Origin of an ephemeral unit

Each ephemeral unit SHALL have one origin: `blueprint` or `review-request`, with the stable ID of the blueprint version or of the review request. The create route SHALL make the origin `blueprint` only. Only the server SHALL make the origin `review-request`.

#### Scenario: Create route makes the origin blueprint
- **WHEN** a Developer creates an ephemeral unit through the create route
- **THEN** the unit read shows the origin `blueprint` and the stable ID of the blueprint version.

#### Scenario: Origin field in the create body refused
- **WHEN** a caller sends a create with an `origin` field in the body
- **THEN** the server refuses it with 422, names the unknown field, and creates no unit.

#### Scenario: Server starts the origin review-request
- **WHEN** the server starts a unit for a review request with a time to live and an `afterDestroy` value
- **THEN** the unit read shows the origin `review-request`, the stable ID of the review request, and the `afterDestroy` source `review-units-setting`.

#### Scenario: Remove expiry of a review-request origin refused
- **WHEN** a principal with manage on the unit removes the expiry of a unit of the origin `review-request`
- **THEN** the server refuses with 409 `ephemeral.review-request-origin`, names the review request, keeps the expiry, and writes the denial to the audit log.

### Requirement: End of an ephemeral unit by its origin

When the server ends an ephemeral unit before its expiry, it SHALL use the destroy path of the expiry. The approval wait, the retry bound and `afterDestroy` stay the same.

#### Scenario: End before expiry
- **WHEN** the server ends an active unit with a reason
- **THEN** the unit goes to expiry-expired, one destroy job starts, and the audit entry names the reason.

#### Scenario: Second end changes nothing
- **WHEN** the server ends a unit that is already on the destroy path
- **THEN** no second destroy job starts and the state does not change.

### Requirement: Authorization of ephemeral endpoints

Where ephemeral endpoints run, the server SHALL check the declared authorization action on the named object before the action.

#### Scenario: Actions declared
- **WHEN** a principal calls the create, extend, or review request endpoint of an ephemeral unit
- **THEN** the server checks create on the collection for create, manage on the unit for extend and remove, and approve on the unit for the review request.

### Requirement: Audit of expiry destroy

When the server starts or approves a destroy at expiry, the server SHALL write an audit entry with the actor, the job ID, and the reason expiry.

#### Scenario: Destroy audit written
- **WHEN** the server starts or approves a destroy at expiry
- **THEN** the audit log holds actor expiry, job ID, and reason expiry for the start and for each approval.

### Requirement: Refuse an ephemeral unit without a runner pool

When a Developer requests an ephemeral unit in a namespace that has no runner pool with the purpose `jobs`, the server SHALL refuse the request with 409 and the error code `runner.pool-required` and SHALL make no unit and store no expiry.

#### Scenario: No runner pool refused
- **WHEN** a Developer requests an ephemeral unit in a namespace with no runner pool for jobs
- **THEN** the server answers 409 with the code `runner.pool-required` and the errorArgs `purpose` with the value `jobs` and `feature` with the value `ephemeral-units`, and makes no unit and stores no expiry.

#### Scenario: Caller without the action gets the existing denial
- **WHEN** a caller without the create action requests an ephemeral unit in a namespace with no runner pool for jobs
- **THEN** the server answers with the existing denial, 403, or 404 when the caller cannot read the namespace, never 409, and makes no unit and stores no expiry.

### Requirement: Expiry without a runner pool

When an ephemeral unit reaches its expiry time and the namespace has no runner pool with the purpose `jobs`, the server SHALL keep the unit in the state expiry-expired and SHALL write an audit entry with the code `runner.pool-required`.

#### Scenario: No runner pool when due
- **WHEN** the last runner pool for jobs of the namespace was deleted and an ephemeral unit reaches its expiry time
- **THEN** the server starts no job, writes an audit entry with the code `runner.pool-required`, and keeps the unit in the state expiry-expired, and the unit read names the code.

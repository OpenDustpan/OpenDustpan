# output-sharing Specification

## Purpose
This capability covers the namespace setting that gives each new stack or workspace its output sharing rule, and the removal of the rules that name a unit or a collection when the server purges or deletes it. It also covers the audit entry of a refused output read: its request fields and the limit on the number of entries.

## Requirements

### Requirement: New-unit rule

When the setting of a namespace is `namespace` and a stack or a workspace is made in it, the server SHALL store one sharing rule on the new unit that names the namespace of the unit, in the transaction that makes the unit. When the setting is `nobody`, the server SHALL store no rule.

#### Scenario: Default nobody gives no rule
- **WHEN** a unit is made in a namespace that never set the setting
- **THEN** the unit has no sharing rule.

#### Scenario: Namespace gives one rule
- **WHEN** an administrator sets the setting to `namespace` and a stack or a workspace is made
- **THEN** the unit has one rule that names its namespace, and the audit log holds the entry of that rule.

#### Scenario: Fault before the commit
- **WHEN** the store fails after the rule write and before the commit
- **THEN** no unit, no rule and no audit entry exists.

#### Scenario: Default change keeps units
- **WHEN** an administrator changes the setting
- **THEN** the units that exist keep their rules, and only later units use the new value.

### Requirement: Rules of a purged object

When a unit is purged or a collection is deleted, the server SHALL remove each local rule that names its stable ID and list the removed rules in the audit entry in the same transaction. The server SHALL leave every other namespace unchanged.

#### Scenario: Purge
- **WHEN** a unit is purged or a collection is deleted
- **THEN** rules that name that producer or consumer in the same namespace are removed and audited. A rule in another namespace with the same ID stays.

### Requirement: Rules at unit, collection and namespace level

When a caller with `unit:manage-sharing` on a unit, a collection or a namespace saves a rule, the server SHALL store it by stable ID and answer 201 with the rule.

#### Scenario: Collection rule
- **WHEN** an administrator saves a rule on a producer that names a collection of the namespace
- **THEN** the rule is stored with the stable ID of the collection and `Find` matches each unit that the collection holds.

#### Scenario: Invalid target
- **WHEN** a rule names a principal, a whole other namespace, an unknown unit or collection, or a stable ID that belongs to another object
- **THEN** the save answers 400 or 404 and stores no rule.

#### Scenario: Collection made again
- **WHEN** a collection is removed and made again with the same name, in any namespace
- **THEN** the new collection does not match the old rule, and the removal deleted the old rule.

#### Scenario: Consumer in another namespace
- **WHEN** a rule names a unit or a collection of another namespace
- **THEN** the server returns 400 before looking up the consumer and stores no rule, even when both namespaces use the same database.

#### Scenario: Consumer ID with a bad format
- **WHEN** a caller supplies a consumer ID with an invalid format
- **THEN** the save answers 400 and stores no rule.

#### Scenario: A remote reader needs the network API
- **WHEN** a job of another namespace requests direct access
- **THEN** no rule in the producer database can match that consumer.

#### Scenario: Duplicate and limit
- **WHEN** a rule with the same producer and consumer exists, or the producer has 100 rules
- **THEN** the save answers 409 and stores nothing.

#### Scenario: Caller without the action
- **WHEN** a caller holds `unit:read-access` and not `unit:manage-sharing`
- **THEN** the save and the removal answer 403.

### Requirement: Rule list and removal

When a caller lists the rules of a producer, the server SHALL answer the rules whose producer is that object, ordered by ID, and SHALL need `unit:read-access` on a unit, `collection:read-access` on a collection and `namespace:read-access` on a namespace (owner, 2026-11-20). When a caller with `unit:manage-sharing` removes a rule, the server SHALL remove it only when its producer is the object of the route.

#### Scenario: Collection rules listed
- **WHEN** a caller with `collection:read-access` on a collection lists its rules
- **THEN** the answer holds the rules whose producer is that collection, ordered by ID, and no rule of a unit, of a sibling collection or of the namespace.

#### Scenario: Namespace rules listed
- **WHEN** a caller with `namespace:read-access` on a namespace lists its rules
- **THEN** the answer holds the rules whose producer is that namespace, ordered by ID.

#### Scenario: List with the wrong read action
- **WHEN** a caller holds `unit:read-access`, `collection:read-access` or `namespace:read-access` on another object kind than the object of the list route, or holds `unit:manage-sharing` only
- **THEN** the list answers 403 and names the action.

#### Scenario: Removal on another producer
- **WHEN** a caller removes a rule by the ID of a rule of another producer
- **THEN** the answer is 404 and the rule stays.

### Requirement: Rule audit

When a rule is saved or removed, the server SHALL append one audit entry with the actor, the producer, the consumer, the action and the rule ID in the transaction of the write.

#### Scenario: Rule change audited
- **WHEN** an administrator saves and removes a rule
- **THEN** the audit log holds one entry for each change.

#### Scenario: Audit append fails
- **WHEN** the append of the entry fails
- **THEN** the rule is not stored or not removed.

### Requirement: Cross-tool job read with rule

When a job token of a consumer named by a sharing rule of the producer requests outputs, the server SHALL return the root outputs of the latest state of the producer.

#### Scenario: Pulumi job reads OpenTofu outputs
- **WHEN** a job token of a Pulumi consumer named by a producer rule requests the outputs
- **THEN** the server returns the root outputs of the latest state of the producer and records an audit entry for the read.

#### Scenario: OpenTofu job reads Pulumi outputs
- **WHEN** a job token of an OpenTofu consumer named by a producer rule requests the outputs
- **THEN** the server returns the root outputs of the latest state and records an audit entry for the read.

#### Scenario: Producer with no state
- **WHEN** a named consumer job requests outputs and the producer has no latest state
- **THEN** the server returns 404 with error code unit.not-found and records an audit entry.

#### Scenario: Self read still needs starter grants
- **WHEN** a job token requests outputs of its own consumer unit
- **THEN** the server returns its own root outputs only when the starter holds unit:read-outputs and unit:read-secrets for secret outputs, else it denies with 403.

#### Scenario: Empty collection matches nothing
- **WHEN** the only naming rule names a collection with no member units
- **THEN** the server denies the read with 403, error code access.denied, and a denial audit entry.

#### Scenario: Consumer namespace rule
- **WHEN** a rule names the consumer namespace and a job of that namespace requests the outputs
- **THEN** the server returns the outputs and records an audit entry.

#### Scenario: Member collection rule
- **WHEN** a rule names a collection and the consumer unit is a member at read time
- **THEN** the server returns the outputs and records an audit entry.

#### Scenario: Cross-namespace consumer unit
- **WHEN** a job of another namespace requests direct access to a producer
- **THEN** the server returns the same 404 as for an unknown unit without matching a local rule or returning outputs. It writes a denied audit entry with the check `caller` in the namespace of the request path when that namespace exists, else in the namespace of the job. The entry names the job, the token ID, the path namespace and the unit ID. Nothing of the entry reaches the job.

#### Scenario: Producer collection rule
- **WHEN** a rule names a producer collection or namespace and a named consumer job requests outputs of a member
- **THEN** the server returns the outputs for each member producer under the rule.

### Requirement: Deny read with no rule

When no sharing rule of the producer names the consumer unit, collection, or namespace, the server SHALL deny the outputs read with 403.

#### Scenario: Read with no rule
- **WHEN** a job token requests outputs of a unit that no sharing rule names for its consumer
- **THEN** the server denies the read with 403, error code access.denied, and a denial audit entry.

### Requirement: Unknown or hidden producer

When the producer does not exist or the starter cannot see it, the server SHALL return 404 without revealing whether the unit exists.

#### Scenario: Producer does not exist
- **WHEN** a job token requests outputs of a unit ID that does not exist
- **THEN** the server returns 404 with error code unit.not-found and an audit entry with available request IDs.

#### Scenario: Producer in another namespace without visibility
- **WHEN** a job token requests outputs of a unit that the starter cannot see
- **THEN** the server returns 404 with error code unit.not-found and no producer details.

### Requirement: Shared job outputs exclude secret values

A same-namespace rule SHALL share only non-secret root values. It SHALL grant no access to producer ciphertext, secret values or the producer decrypt operation.

#### Scenario: Masked list
- **WHEN** a named job lists outputs that include a secret
- **THEN** the server returns a marker with no secret value or ciphertext.

#### Scenario: Named secret
- **WHEN** a job of another unit requests a single secret output
- **THEN** the server refuses the request even if the starter has a grant to read secrets.

#### Scenario: Client-encrypted latest state
- **WHEN** a named job requests outputs of client-encrypted state
- **THEN** the server returns 409 and no state.

#### Scenario: Starter deleted or disabled
- **WHEN** the starter principal is deleted, disabled, expired, or its token is expired at read time
- **THEN** the server denies the read with 403, error code access.denied, and a denial audit entry.

### Requirement: Recheck at each read

When a job reads outputs of another unit, the server SHALL recheck the naming rule and the current starter grants at each read, after the load of the values and before any value leaves the server.

#### Scenario: Rule removed mid-job
- **WHEN** the producer rule is deleted after the job starts and before the job reads
- **THEN** the server denies the next read with 403, error code access.denied, and a denial audit entry.

#### Scenario: Rule removed during the load
- **WHEN** the producer rule is deleted while the server loads the outputs of a read
- **THEN** the server denies that read with 403, error code access.denied, and a denial audit entry, and no output value leaves the server.

#### Scenario: Starter grant revoked mid-job
- **WHEN** the starter loses unit:read-outputs after the job starts and before the job reads
- **THEN** the server denies the next read with 403, error code access.denied, and a denial audit entry.

#### Scenario: Membership removed mid-job
- **WHEN** the consumer unit leaves the named collection after the job starts and before the job reads
- **THEN** the server denies the next read with 403, error code access.denied, and a denial audit entry.

### Requirement: Reject hostile read kind

When an outputs read names an object kind outside the allowlist, the server SHALL reject the request.

#### Scenario: Principal name as consumer
- **WHEN** an outputs read presents a principal name where a unit, collection, or namespace is required
- **THEN** the server rejects the request with 403, error code access.denied, and a denial audit entry.

### Requirement: Output routes covered

When a caller reads outputs through a covered outputs route, the server SHALL enforce unit:read-outputs on the producer object and the naming rule of decision 5.

#### Scenario: Tool-neutral outputs route
- **WHEN** a job token calls GET /api/dustpan/v1/namespaces/{namespace}/units/{unit_id}/outputs
- **THEN** the server checks unit:read-outputs on the producer and the naming rule.

#### Scenario: TFE and remote-state outputs routes
- **WHEN** a job token reads through current-state-version-outputs, state-version-outputs/{id}, or terraform_remote_state
- **THEN** the server checks the same action and rule before it answers.

#### Scenario: Undriven CLI version
- **WHEN** a caller reads through a route with a CLI version that no e2e step drives
- **THEN** the server returns the version error that names the supported e2e-driven versions.

### Requirement: Stable producer and consumer identity

When a unit is renamed or made again, the server SHALL match sharing rules by stable ID and never by name.

#### Scenario: Producer renamed
- **WHEN** the producer unit is renamed and a named consumer job reads
- **THEN** the server still matches the rule and returns the outputs.

#### Scenario: Producer removed and made again
- **WHEN** the producer unit is removed and made again under the same name
- **THEN** the server denies the read with 403, error code access.denied, until a new rule names the new stable ID.

#### Scenario: Consumer renamed
- **WHEN** a consumer unit named by stable ID is renamed and its job reads
- **THEN** the server still matches the rule and returns the outputs.

#### Scenario: Consumer removed and made again
- **WHEN** a consumer unit is removed and made again under the same name
- **THEN** the server denies the read with 403, error code access.denied, until a new rule names the new stable ID.

#### Scenario: Job with no unit attachment
- **WHEN** a job token with no consumer unit attachment requests outputs of another unit
- **THEN** the server denies the read with 403, error code access.denied.

### Requirement: Rate-limit denied reads

When one job token repeats a denied outputs read past the limit, the server SHALL return 429 for further denied reads until the window ends.

#### Scenario: Repeated denials limited
- **WHEN** one job token repeats a denied outputs read past the limit
- **THEN** the server returns 429 with no further audit writes until the window ends.

### Requirement: Fail closed on audit failure

If the audit write for an outputs read fails, or the audit write for a denial of a job by the sharing check fails, then the server SHALL fail the request with 500 and return no outputs. A personal denial keeps its status, as "Append failure stays refused" says.

#### Scenario: Audit write fails on read
- **WHEN** the audit write fails during a successful outputs read
- **THEN** the server fails the read with 500 and returns no outputs.

#### Scenario: Audit write fails on denial
- **WHEN** the audit write fails while the sharing check denies an outputs read of a job
- **THEN** the server returns 500 with no outputs.

### Requirement: ReadOutputs

When a consumer reads the outputs of a stack with a running journaled update, the server SHALL return the outputs of the last completed checkpoint.

#### Scenario: Read during journaled update
- **WHEN** a consumer reads the outputs of a stack with a running journaled update
- **THEN** the server returns the outputs and the state version id of the last completed checkpoint, not the outputs of the running batches

### Requirement: NameSourceCheckpoint

When an output read serves the last completed checkpoint, the server SHALL return the state version id of that checkpoint with field updateRunning.

#### Scenario: Read names completed version during update
- **WHEN** an output read serves the last completed checkpoint during a running update
- **THEN** the answer carries the state version id of the completed checkpoint with field updateRunning set to true

#### Scenario: ServePinnedCheckpointWithoutUpdate
- **WHEN** an output read serves a completed checkpoint with no running update
- **THEN** the answer carries the state version id of that checkpoint with field updateRunning set to false

### Requirement: RefuseReadWithNoCheckpoint

When an authorized consumer reads the outputs of a stack with no completed checkpoint, the server SHALL refuse the read with a 404 unit.no-state error.

#### Scenario: Read before first checkpoint
- **WHEN** a consumer reads the outputs of a stack with no completed checkpoint
- **THEN** the server refuses the read with a 404 unit.no-state error

#### Scenario: Read after producer delete
- **WHEN** a consumer reads the outputs of a deleted producer stack
- **THEN** the server refuses the read with a 404 unit.not-found error against the stable producer id

#### Scenario: Producer removed and remade by name
- **WHEN** a producer is removed and remade with the same name after a consumer read
- **THEN** the server refuses the read against the old stable producer id with a 404 unit.not-found error

### Requirement: RefuseReadWithoutSharingRule

When a consumer without a sharing rule reads the outputs of a producer stack, the server SHALL refuse the read with a 403 access.denied error.

#### Scenario: Read without rule
- **WHEN** a consumer without a sharing rule reads the outputs of a producer stack
- **THEN** the server refuses the read with a 403 access.denied error

#### Scenario: Rule removed in flight
- **WHEN** the sharing rule is removed before a running output read completes
- **THEN** the server refuses the read with a 403 access.denied error

### Requirement: RefuseReadWithoutGrant

When a caller without unit:read-outputs reads the outputs of a producer stack, the server SHALL refuse the read with a 404 unit.not-found error.

#### Scenario: Read without unit read-outputs grant
- **WHEN** a caller without unit:read-outputs reads the outputs of a producer stack
- **THEN** the server refuses the read with a 404 unit.not-found error

### Requirement: DenyBeforeNotFound

When a read lacks the grant or the sharing rule and the checkpoint is also missing, the server SHALL authorize before checking for state, concealing a missing producer grant with 404 and refusing a visible producer without a rule with 403.

#### Scenario: Missing grant and missing checkpoint
- **WHEN** a read lacks the grant and the checkpoint is also missing
- **THEN** the server returns 404 unit.not-found and never reveals checkpoint existence

### Requirement: StableReadDuringCompletionRace

When an output read races the completion of a running update, the server SHALL serve one completed checkpoint and return its state version id.

#### Scenario: Checkpoint completes during read
- **WHEN** a checkpoint completes between the running-update check and the checkpoint load
- **THEN** the server serves one completed checkpoint and returns its state version id

#### Scenario: Update cancelled or failed mid-journal
- **WHEN** a consumer reads after a journaled update was cancelled or failed
- **THEN** the server serves the last completed checkpoint before the failed update

#### Scenario: Restart mid-journal
- **WHEN** the server restarts during a journaled update and a consumer reads before the update completes
- **THEN** the server serves the last completed checkpoint and never the partial journal

### Requirement: Denial entry carries request fields

When the server refuses an output read, the server SHALL write SourceIP, UserAgent and RequestID in the denial audit entry.

#### Scenario: Denied read without rule records request fields
- **WHEN** the server refuses an output read with 403 for no sharing rule
- **THEN** the denial audit entry holds the SourceIP, UserAgent and RequestID of the request

#### Scenario: Denied read of client-encrypted state records request fields
- **WHEN** the server refuses an output read with 409 for client-encrypted state
- **THEN** the denial audit entry holds the SourceIP, UserAgent and RequestID of the request

### Requirement: Bounded request fields

When the server writes the denial audit entry, the server SHALL store the observed request fields within the existing audit bounds.

#### Scenario: Empty fields stay empty
- **WHEN** the observed request fields are empty
- **THEN** the denial audit entry holds empty values and the read stays refused

#### Scenario: Overlong user agent stays bounded
- **WHEN** the observed user agent exceeds the audit bounds
- **THEN** the denial audit entry holds the bounded values and the read stays refused

### Requirement: Denial flood is limited

When denied output reads exceed the recorder budget, the server SHALL stop denial audit writes through the limiter.

#### Scenario: Flood of denied reads is limited
- **WHEN** denied output reads exceed the recorder budget
- **THEN** further denial entries stop while reads stay refused

### Requirement: Dropped denials are counted

If the limiter drops the denial audit entry, then the server SHALL still refuse the output read, write no entry for that denial, and carry the number of dropped denials in a later entry.

#### Scenario: A dropped denial writes no entry of its own
- **WHEN** the limiter drops the denial audit entry
- **THEN** the server writes no entry for that denial and the read stays refused

#### Scenario: A later entry carries the count
- **WHEN** the window of a caller ends with dropped denials
- **THEN** the next denial entry of that caller, or a separate entry of the limiter, holds the number of dropped denials

### Requirement: Append failure stays refused

If the denial audit append fails, then the server SHALL still refuse the output read.

#### Scenario: Audit append failure stays refused
- **WHEN** a personal read denial audit append fails for a reason other than the limiter
- **THEN** the read answers 403 or 409 with no output values

#### Scenario: Job denial audit cannot be saved
- **WHEN** the sharing check denies a read of a job, and the job has exhausted its denial budget or the denial append fails
- **THEN** the server returns 429 for the exhausted budget or 500 for the failed append and releases no outputs

### Requirement: Allowed read after rule writes no denial

When a sharing rule allows the output read, the server SHALL return the outputs without a denial audit entry.

#### Scenario: Read allowed after sharing rule
- **WHEN** a sharing rule names the consumer after an earlier refusal
- **THEN** the server returns the outputs and writes no denial entry

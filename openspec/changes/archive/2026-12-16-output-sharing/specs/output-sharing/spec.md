## ADDED Requirements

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

If the audit write for an outputs read or denial fails, then the server SHALL fail the request with 500 and return no outputs.

#### Scenario: Audit write fails on read
- **WHEN** the audit write fails during a successful outputs read
- **THEN** the server fails the read with 500 and returns no outputs.

#### Scenario: Audit write fails on denial
- **WHEN** the audit write fails during a denied outputs read
- **THEN** the server returns 500 with no outputs.

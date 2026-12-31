## ADDED Requirements

### Requirement: A rule limits the outputs that it shares
A sharing rule SHALL share each root output that is not secret when it has no list of outputs, and only the outputs of its list when it has one. An output that the rules do not share MUST NOT be in an answer to a job, not even its name.

#### Scenario: Rule with no list
- **WHEN** a rule has no list of outputs and somebody adds a plain output to the producer
- **THEN** the next read of a job of the consumer holds the new output

#### Scenario: Rule with a list
- **WHEN** a rule lists `vpc_id` and the producer also has the plain output `zone`
- **THEN** a job of the consumer gets `vpc_id`, and no answer names `zone`

#### Scenario: Each outputs route
- **WHEN** a job reads the outputs of the producer through the inventory API or through the TFE-compatible API
- **THEN** each answer holds only what the rules share

#### Scenario: One output that is not shared
- **WHEN** a job asks for one output that the rules do not share, plain or secret
- **THEN** the answer is the same 404 as for an output that does not exist

#### Scenario: One named secret
- **WHEN** a job asks for one secret output that a rule names
- **THEN** the answer is 403, and the audit log has a denied entry with the check `secrets`

#### Scenario: State that moves during a read
- **WHEN** a job reads the outputs of a workspace through the inventory API, and a new state comes in while the server loads them
- **THEN** the server answers 409 `unit.state-moved` and no value, and no entry says that the job read a state

#### Scenario: Output name with a hidden character
- **WHEN** the state has a plain output whose name has a hidden character, and the rule shares each plain output
- **THEN** the job gets the output, and the audit entry has the name in its escaped form

#### Scenario: Read of the own unit
- **WHEN** a job reads the outputs of its own unit
- **THEN** no rule applies, and the answer does not change

#### Scenario: Two rules
- **WHEN** a rule of the unit lists `vpc_id` and a rule of its collection lists `zone`, and both name the consumer
- **THEN** the job gets both outputs

### Requirement: A secret output needs its name in the rule
A sharing rule SHALL cover a secret output only when its list of secret outputs has the name. An output that turns from plain to secret MUST stop being shared at the next read, unless the list of secret outputs has it.

#### Scenario: Plain output turns secret
- **WHEN** a rule lists `token` in `outputs` and a new state marks `token` as secret
- **THEN** the next read of a job does not hold `token`
- **AND** the answer of the rule shows its state `secret` and a warning

#### Scenario: Named secret output
- **WHEN** a rule lists `db_password` in `secretOutputs`
- **THEN** a job gets the name and the secret mark, and no value

### Requirement: The answer of a rule shows each name
When a caller saves, changes or reads a rule of a unit, the server SHALL show for each name if the present state has it as a plain output, as a secret output or not at all. A save that names a secret output SHALL say so in a warning.

#### Scenario: Name that is not an output
- **WHEN** a caller saves a rule with a name that the state does not have
- **THEN** the save answers 201 and shows the state `not-found` for the name

#### Scenario: Caller who cannot read the outputs
- **WHEN** the caller holds `unit:manage-sharing` and not `unit:read-outputs`
- **THEN** each name has the state `unknown`, also when the unit has no state
- **AND** the audit log gets no denied entry for a read of outputs

### Requirement: Change of a rule in place
When a caller with `unit:manage-sharing` changes the outputs of a rule, the server SHALL replace both lists in one transaction and refuse a change that is based on an older version.

#### Scenario: Two changes at one time
- **WHEN** two callers read a rule and both change it
- **THEN** the second change answers 412 and changes nothing

### Requirement: Invalid output names
The server SHALL refuse a rule whose lists hold an empty name, a name of more than 256 bytes, a name with a control character, more than 100 names in one list, one name two times, or that shares nothing.

#### Scenario: Name in both lists
- **WHEN** a caller saves a rule with `token` in `outputs` and in `secretOutputs`
- **THEN** the save answers 400 and stores no rule

#### Scenario: Rule that shares nothing
- **WHEN** a caller saves a rule with an empty `outputs` and no name in `secretOutputs`
- **THEN** the save answers 400 and stores no rule

## MODIFIED Requirements

### Requirement: Cross-tool job read with rule

When a job token of a consumer named by a sharing rule of the producer requests outputs, the server SHALL return the root outputs of the latest state of the producer that the rules share.

#### Scenario: Pulumi job reads OpenTofu outputs
- **WHEN** a job token of a Pulumi consumer named by a producer rule requests the outputs
- **THEN** the server returns the shared root outputs of the latest state of the producer and records an audit entry for the read.

#### Scenario: OpenTofu job reads Pulumi outputs
- **WHEN** a job token of an OpenTofu consumer named by a producer rule requests the outputs
- **THEN** the server returns the shared root outputs of the latest state and records an audit entry for the read.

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

### Requirement: Shared job outputs exclude secret values

A same-namespace rule SHALL share only non-secret root values. A secret output that a rule names SHALL appear with its name and its secret mark, and a secret output that no rule names MUST NOT appear. It SHALL grant no access to producer ciphertext, secret values or the producer decrypt operation.

#### Scenario: Masked list
- **WHEN** a named job lists outputs that include a secret that a rule names
- **THEN** the server returns a marker with no secret value or ciphertext.

#### Scenario: Named secret
- **WHEN** a job of another unit requests a single secret output that a rule names
- **THEN** the server refuses the request even if the starter has a grant to read secrets.

#### Scenario: Client-encrypted latest state
- **WHEN** a named job requests outputs of client-encrypted state
- **THEN** the server returns 409 and no state.

#### Scenario: Starter deleted or disabled
- **WHEN** the starter principal is deleted, disabled, expired, or its token is expired at read time
- **THEN** the server denies the read with 403, error code access.denied, and a denial audit entry.

### Requirement: Rule audit

When a rule is saved, changed or removed, the server SHALL append one audit entry with the actor, the producer, the consumer, the action, the rule ID and the names of the outputs in the transaction of the write. The entry of a change SHALL hold the names before and after.

#### Scenario: Rule change audited
- **WHEN** an administrator saves, changes and removes a rule
- **THEN** the audit log holds one entry for each change.

#### Scenario: Audit append fails
- **WHEN** the append of the entry fails
- **THEN** the rule is not stored, not changed or not removed.

### Requirement: Recheck at each read

When a job reads outputs of another unit, the server SHALL recheck the naming rule and the current starter grants at each read, after the load of the values and before any value leaves the server. The outputs of the answer SHALL be those that the rules share at this check. The audit entry of the read SHALL name them and each rule that shared one of them.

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

#### Scenario: Rule narrowed during the load
- **WHEN** a caller removes an output from a rule while the server loads the outputs of a read
- **THEN** the answer and its audit entry do not hold that output.

#### Scenario: Two rules in the audit entry
- **WHEN** three rules match a read and two of them share an output of the answer
- **THEN** the change `outputs` of the audit entry names these two rules, and the change `rules` names all three.

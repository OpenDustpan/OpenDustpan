## ADDED Requirements

### Requirement: A profile reads the outputs of a unit of any tool
When an open runs a block `outputs/opendustpan`, the server SHALL answer the named root outputs of the latest state of each source unit, for a source of each supported tool.

#### Scenario: OpenTofu reads a Pulumi stack
- **WHEN** a job of an OpenTofu workspace opens a profile whose block names an output of a Pulumi stack, and both checks pass
- **THEN** the plan gets the value of the output

#### Scenario: Pulumi reads an OpenTofu workspace
- **WHEN** a job of a Pulumi stack opens a profile whose block names an output of an OpenTofu workspace, and both checks pass
- **THEN** the preview gets the value of the output

#### Scenario: Source with no state or no such output
- **WHEN** the source unit has no state, or its state has no output with the name
- **THEN** the open fails, names the source unit and the output, and answers no value

#### Scenario: State that the client encrypted
- **WHEN** the client encrypted the latest state of the source unit
- **THEN** the open fails and gives this reason

### Requirement: The stored source is a stable ID
The server SHALL store the stable ID of each source unit with the revision, and an open MUST NOT look up the name.

#### Scenario: Renamed source
- **WHEN** somebody renames the source unit after the save
- **THEN** the next open reads the same unit

#### Scenario: Source made again
- **WHEN** somebody deletes the source unit and makes a unit with the same name
- **THEN** the open fails and names the reference

#### Scenario: Source in another namespace
- **WHEN** a block names a unit of another namespace
- **THEN** the save fails, and the answer does not tell whether the unit exists

### Requirement: The author can read what the profile names
The server SHALL refuse a save when the author does not hold `unit:read-outputs` on each source unit, and `unit:read-secrets` for a secret output.

#### Scenario: Author with no read of secrets
- **WHEN** an author with only `unit:read-outputs` saves a block with `secretOutputs`
- **THEN** the save answers 403, stores no revision and writes a denied audit entry

### Requirement: A job open needs the sharing rule and the authority
For an open by a job, the server SHALL answer an output only when a sharing rule of the source names the unit of the job, and the attachment authority holds `unit:read-outputs` on the source. A secret output MUST also have its name in the rule, and the authority MUST hold `unit:read-secrets`. The server SHALL check both at the job start and at each open.

#### Scenario: Rule missing
- **WHEN** the authority holds each action and no sharing rule names the unit of the job
- **THEN** the job start fails and names the source unit and the unit of the job

#### Scenario: Authority missing
- **WHEN** a sharing rule names the unit of the job and the authority lacks an action, also when the person who started the job holds it
- **THEN** the job start fails with `profile.attachment-authority`

#### Scenario: Secret that the rule does not name
- **WHEN** a sharing rule names the unit of the job and does not name the secret output
- **THEN** the open fails and answers no value

#### Scenario: Rule removed after the start
- **WHEN** somebody removes the rule after the job started and before the open, or during the read of the values
- **THEN** the open fails and no value leaves the server

### Requirement: A secret output stays masked
The server SHALL mark each output of `secretOutputs` as secret through the open, and the job log MUST NOT hold its value.

#### Scenario: Secret in the log
- **WHEN** a step prints a secret output of a source unit
- **THEN** the log shows `[masked]`

#### Scenario: Secret in the plain list
- **WHEN** an output of `outputs` is secret in the state, or holds a secret inside an object
- **THEN** the open fails, names the output and the list `secretOutputs`, and answers no value

### Requirement: An untrusted run gets no output
The server SHALL refuse a block `outputs/opendustpan` for a job whose ref is not protected.

#### Scenario: Flag on the block
- **WHEN** a document sets `allowUntrustedPreviews` on the block
- **THEN** the save answers 400

#### Scenario: Plan of an unprotected ref
- **WHEN** a job of an unprotected ref reaches the block
- **THEN** the server reads no state and answers no value

### Requirement: Each read has an audit entry
The server SHALL write one audit entry for each source unit of each open, allowed or denied, and MUST NOT answer a value when the write fails.

#### Scenario: Entry of a read
- **WHEN** a job reads two source units through one block
- **THEN** the audit log has two entries, and each one names its source unit, the state, the outputs, the job and the authority, with no value

#### Scenario: Audit write fails
- **WHEN** the audit store fails during an open
- **THEN** the open fails and answers no value

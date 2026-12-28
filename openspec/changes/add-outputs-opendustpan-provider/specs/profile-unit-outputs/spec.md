## ADDED Requirements

### Requirement: A profile reads the outputs of a unit of any tool
When an open runs a block `outputs/opendustpan`, the server SHALL answer the named root outputs of the latest state of each source unit, for a source of each supported tool.

#### Scenario: OpenTofu reads a Pulumi stack
- **WHEN** a job of an OpenTofu workspace opens a profile whose block names an output of a Pulumi stack, and both checks pass
- **THEN** the plan gets the value of the output

#### Scenario: Pulumi reads an OpenTofu workspace
- **WHEN** a job of a Pulumi stack opens a profile whose block names an output of an OpenTofu workspace, and both checks pass
- **THEN** the preview gets the value of the output

#### Scenario: Source with no state
- **WHEN** the source unit has no state
- **THEN** the job start fails and names the source unit

#### Scenario: Missing output
- **WHEN** a job opens the block, and the output does not exist, no rule shares it, or it is a secret that no rule names
- **THEN** the open fails with one message for the three causes, and answers no value

#### Scenario: Missing output in a direct open
- **WHEN** a person opens the profile and the output does not exist
- **THEN** the open fails and says that the source unit has no such output

#### Scenario: State that moves
- **WHEN** a new state of a source workspace comes in during the read, and again during the second read
- **THEN** the open fails and answers no value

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

#### Scenario: Rollback after the source was made again
- **WHEN** a person rolls a profile back to a revision whose source unit was deleted and made again with the same name
- **THEN** the rollback succeeds, the new revision keeps the old ID, and the next open fails and names the reference

#### Scenario: Rollback with no read of the source
- **WHEN** a person rolls a profile back and does not hold `unit:read-outputs` on a source unit that exists
- **THEN** the rollback answers 403, stores no revision and writes a denied audit entry

#### Scenario: Rollback with a deleted source
- **WHEN** a person rolls a profile back, a source unit is deleted and a restore can still bring it back, and the person does not hold `unit:read-outputs` on it
- **THEN** the rollback answers 403, stores no revision and writes a denied audit entry

#### Scenario: Rollback to a revision that nobody checked
- **WHEN** the text of the revision has a block that a save refuses, or a source that the revision does not hold
- **THEN** the rollback answers 400, stores no revision and writes a failed audit entry

### Requirement: An attach checks the source units
The server SHALL refuse an attach and a re-authorize when the caller does not hold `unit:read-outputs` on each source unit of the profile and of each profile that it imports.

#### Scenario: Attach with no read of the source
- **WHEN** a caller with each attach action and no `unit:read-outputs` on a source unit attaches the profile
- **THEN** the attach answers 403, stores nothing and writes a denied audit entry

### Requirement: The author can read what the profile names
The server SHALL refuse a save when the author does not hold `unit:read-outputs` on each source unit.

#### Scenario: Author with no read of outputs
- **WHEN** an author with `unit:read` and not `unit:read-outputs` on the source saves the block
- **THEN** the save answers 403, stores no revision and writes a denied audit entry

### Requirement: A job open needs the sharing rule and the authority
For an open by a job, the server SHALL answer an output only when a sharing rule of the source names the unit of the job and shares the output, and the attachment authority holds `unit:read-outputs` on the source. The server SHALL check the rule and the authority at the job start and at each open. A read of the unit of the job itself needs no rule.

#### Scenario: Rule missing
- **WHEN** the authority holds the action and no sharing rule names the unit of the job
- **THEN** the job start fails and names the source unit and the unit of the job

#### Scenario: Authority missing
- **WHEN** a sharing rule names the unit of the job and the authority lacks the action, also when the person who started the job holds it
- **THEN** the job start fails with `profile.attachment-authority`

#### Scenario: Output that the rule does not share
- **WHEN** a sharing rule names the unit of the job and limits its outputs to other names
- **THEN** the open fails and answers no value

#### Scenario: Rule removed after the start
- **WHEN** somebody removes the rule, or takes the output out of it, after the job started and before the open, or during the read of the values
- **THEN** the open fails and no value leaves the server

### Requirement: A secret output is refused
The server SHALL fail an open that names a secret output, or an output that holds a secret, and MUST NOT answer an empty or masked value in its place.

#### Scenario: Secret output
- **WHEN** a block names a secret output that a sharing rule names, or a direct open reads a secret output
- **THEN** the open fails, names the output and says that the provider does not support a secret output yet

#### Scenario: Plain output turns secret
- **WHEN** a new state marks an output of the block as secret after the job started
- **THEN** the next open of the job fails and answers no value

### Requirement: An untrusted run gets no output
The server SHALL refuse a block `outputs/opendustpan` for a job whose ref is not protected.

#### Scenario: Flag on the block
- **WHEN** a document sets `allowUntrustedPreviews` on the block
- **THEN** the save answers 400

#### Scenario: Plan of an unprotected ref
- **WHEN** a job of an unprotected ref reaches the block
- **THEN** the open fails and names the block, and the server reads no state

### Requirement: Each read has an audit entry
The server SHALL write one audit entry for each source unit of each allowed open by a job, and the entry of a direct open SHALL name the source units and the outputs. The server MUST NOT answer a value when the write fails. A denied open SHALL write a denied entry within the limit on denied reads.

#### Scenario: Entry of a read
- **WHEN** a job reads two source units through one block
- **THEN** the audit log has two entries, and each one names its source unit, the state, the outputs, the job and the authority, with no value

#### Scenario: Denials of two jobs
- **WHEN** one job uses up its limit on denied reads, and another job of the namespace has a denied open
- **THEN** the audit log has the denied entry of the other job

#### Scenario: Audit write fails
- **WHEN** the audit store fails during an open
- **THEN** the open fails and answers no value

#### Scenario: Many denied opens
- **WHEN** one job repeats a denied open past the limit
- **THEN** each open still fails, and the server stops the denied entries until the window ends

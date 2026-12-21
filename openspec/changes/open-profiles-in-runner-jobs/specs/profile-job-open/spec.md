## ADDED Requirements

### Requirement: A job fixes its profiles at start
The server SHALL store in the job each attached profile and each profile that it reads, by stable ID and revision. A later change of an attachment, a tag or a profile MUST NOT change the job.

#### Scenario: New revision after the start
- **WHEN** a person saves a new revision after a job started
- **THEN** each phase of that job reads the old revision
- **AND** the next job reads the new revision

### Requirement: An unprotected ref opens no profile
The server SHALL refuse the start of a job whose unit has an attachment and whose ref is not a protected branch, with `job.secrets-withheld`. A start by commit hash is not a protected branch.

#### Scenario: Plan of a feature branch
- **WHEN** a person starts a plan of a unit with an attachment from a branch that is not protected
- **THEN** the server answers 409 `job.secrets-withheld` and names the ref
- **AND** no job exists

### Requirement: The attachment authority decides a job open
The server SHALL check at the job start and at each tool step that the authority is active and still holds each action of an attach. A failure MUST fail closed and write an audit entry with the outcome denied.

#### Scenario: Authority loses profile:open during a job
- **WHEN** the authority loses `profile:open` before a tool step
- **THEN** the credentials request fails, the tool does not start and the step names the attachment

### Requirement: The tool step gets the exports of its profiles
The server SHALL answer `exports.files`, `exports.variables` and, for OpenTofu, `exports.opentofu` only to a step of the role `tool` of the live phase. A secret in `exports.variables` and a value marked never store in `exports.opentofu` MUST be refused.

#### Scenario: OpenTofu plan reads its profile
- **WHEN** a plan job of a workspace with an attached profile runs on a runner
- **THEN** OpenTofu reads the variable, the file and the value of the profile

#### Scenario: Hook step
- **WHEN** a step of the role `hook` asks for its credentials
- **THEN** the server refuses the request and the step gets no value of a profile

### Requirement: No log holds a secret of a profile
The launcher SHALL mask each secret of the profile before it writes a file or starts the tool.

#### Scenario: Tool prints a secret
- **WHEN** the tool prints a secret of the profile
- **THEN** the job log shows `[masked]` in its place

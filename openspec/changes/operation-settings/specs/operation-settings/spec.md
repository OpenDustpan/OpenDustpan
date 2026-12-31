## ADDED Requirements

### Requirement: Standard project

The system SHALL use the supported tool defaults and report their origins, and SHALL refuse an image that the runner cannot use.

#### Scenario: Standard project

- **WHEN** no overrides are selected
- **THEN** the system must use the supported tool defaults and report their origins

#### Scenario: Image that no runner can use

- **WHEN** the selected settings name an image and the runner starts no container for a phase
- **THEN** the system must refuse the start, say that the block names an image and write an audit entry with the outcome denied

### Requirement: Resolution without a credential

The system SHALL resolve the execution settings without the open of a profile and without a login.

#### Scenario: Settings of a profile

- **WHEN** a unit selects a profile as the source of its execution settings
- **THEN** the system must read the execution block of the profile, open no profile session and record the profile ID and the revision in the job

### Requirement: Explicit source missing

The system SHALL refuse execution, except a drift check, and name the missing source without fallback.

#### Scenario: Explicit source missing

- **WHEN** the selected profile or pinned file cannot be read
- **THEN** the system must refuse execution, name the missing source without fallback and write an audit entry with the outcome denied

### Requirement: Fields of the execution block

The system SHALL accept in an execution block only the image, the commands of the operation kinds and the timeouts.

#### Scenario: Field outside the allowlist

- **WHEN** a file or a profile sets the pool, the identity, the network access, a credential reference or a profile in its execution block
- **THEN** the system must refuse the whole block and not use another value as a silent replacement

#### Scenario: Malformed block

- **WHEN** a block has a second document, a duplicate key, an alias or an image with no digest
- **THEN** the system must refuse the block before use

#### Scenario: File that is a link

- **WHEN** the tree entry of the settings file or of its directory is a symbolic link or a submodule
- **THEN** the system must refuse the start before the read and write an audit entry with the outcome denied

### Requirement: Stored custom steps

The system SHALL refuse a start, except a drift check, when the unit stores custom steps and selects another source of execution settings.

#### Scenario: Stored steps with another source

- **WHEN** a unit stores custom steps and selects another source of execution settings
- **THEN** the system must start nothing, name the unit and the command that moves the steps, and write an audit entry with the outcome denied

#### Scenario: Move to a profile that the unit does not select

- **WHEN** a person moves the steps to a named profile that the unit does not select
- **THEN** the system must move the steps to that profile and give a warning that the steps do not run

### Requirement: Size of the execution block

The system SHALL limit the execution block to 64 KiB at the write of a profile and at the read of the file.

#### Scenario: Block above the limit

- **WHEN** a profile write has an execution block that is larger than 64 KiB
- **THEN** the system must refuse the write and write an audit entry with the outcome denied

#### Scenario: Restore of a block without the action

- **WHEN** a person with `profile:manage` and without `profile:open` restores a deleted profile whose newest revision has an execution block
- **THEN** the system must refuse the restore, name the missing action and the reason, and write an audit entry with the outcome denied

#### Scenario: Block saved without the action

- **WHEN** a person with `profile:write` and without `profile:open` adds, changes or deletes an execution block, also with a rollback, a move of a tag or a create
- **THEN** the system must refuse the write, name the missing action and the reason, and write an audit entry with the outcome denied

### Requirement: Retry of a start

The system SHALL answer a repeated start with the same idempotency key with the first job, also when the source changed between the two calls.

#### Scenario: Source changes between two calls

- **WHEN** a caller repeats a start with the same key after a new revision of the profile
- **THEN** the system must check the actions of the caller for that job and answer with the first job

### Requirement: Commit of an apply

The system SHALL use the execution settings of the plan for its apply.

#### Scenario: Branch moves after the plan

- **WHEN** the pinned branch moves between the plan and the apply
- **THEN** the system must use the execution settings at the commit SHA of the plan

#### Scenario: Revision of the plan cannot be used

- **WHEN** the profile revision of a job is retracted or its profile is deleted before a phase starts
- **THEN** the system must end the job as failed with a reason that asks for a new plan, never use a newer revision and write an audit entry with the outcome denied

#### Scenario: Plan without evidence

- **WHEN** the job of the plan does not hold the evidence of its execution settings
- **THEN** the system must refuse the apply, never read the branch in its place and write an audit entry with the outcome denied

### Requirement: Protection of the pinned branch

The system SHALL show the protection status of the pinned branch and refuse an unprotected branch when the unit requires protection or names no branch. The setting is off by default.

#### Scenario: Pinned branch without protection

- **WHEN** the unit requires a protected branch, and the pinned branch has no protection or the server cannot read its status
- **THEN** the system must refuse the start and write an audit entry with the outcome denied

#### Scenario: Default pin without protection

- **WHEN** the unit selects the repository and names no branch, and the Git host reports no protection for the default branch or does not tell its status
- **THEN** the system must refuse the start, ask for the name of a branch and write an audit entry with the outcome denied, also when the unit does not require a protected branch

### Requirement: Pinned file

The system SHALL check the pinned file at the boundary, as it checks a proposed file.

#### Scenario: Pinned file that is not valid

- **WHEN** the pinned file is above the size limit or has an unknown field
- **THEN** the system must refuse the start and write an audit entry with the outcome denied

### Requirement: Selection of a source

The system SHALL require `unit:manage` and `unit:define-steps` for each change that decides the source or the content of the execution settings of a unit. It SHALL also require `profile:read` on a profile that the change names.

#### Scenario: Source selected without the action

- **WHEN** a caller without one of these actions changes the selector, resets it, or changes the repository of a unit that selects `repository`
- **THEN** the system must refuse the change with 403, name the missing action and write an audit entry with the outcome denied
